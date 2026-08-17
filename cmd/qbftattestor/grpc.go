package main

import (
	"context"
	"fmt"
	"log"
	"net"

	"google.golang.org/grpc"

	"github.com/peersyst/cbdc-node/x/qbftclient/attestor"
	pb "github.com/peersyst/cbdc-node/x/qbftclient/attestor/aggregatorpb"
	apb "github.com/peersyst/cbdc-node/x/qbftclient/attestor/attestorpb"
)

// aggregatorServer speaks the AggregatorService gRPC interface that upstream's
// `cosmos-to-eth` calls in Attested mode. Implementing it is what lets
// cosmos/ibc-relayer drive the outbound leg: the relayer asks proof-api for a
// transaction, proof-api asks this service for signatures.
//
// It shares the HTTP server's verification path deliberately. The security
// property is the same either way: the caller supplies a height and a set of
// packets to look up, never a timestamp and never a commitment. Everything
// signed is read from cbdc-node by this process.
type aggregatorServer struct {
	s *server
}

// GetAttestations returns both attestations upstream needs in one call: the
// state attestation that advances the light client, and the packet attestation
// that proves membership at that height.
func (a *aggregatorServer) GetAttestations(ctx context.Context, req *pb.GetAttestationsRequest) (*pb.GetAttestationsResponse, error) {
	if req.GetHeight() == 0 {
		return nil, fmt.Errorf("height is required")
	}
	height := req.GetHeight()

	ts, err := a.s.chain.blockTimeSeconds(ctx, height)
	if err != nil {
		return nil, fmt.Errorf("cannot verify height %d: %w", height, err)
	}

	// Same freeze guard as the HTTP path. Two different timestamps for one
	// height is terminal, so refuse rather than let a caller induce it. The
	// record is durable before anything is signed (see guard in state.go).
	if err := a.s.guard(height, ts); err != nil {
		return nil, err
	}

	stateData, err := attestor.EncodeState(height, ts)
	if err != nil {
		return nil, err
	}
	stateSig, err := attestor.Sign(a.s.key, attestor.Digest(stateData, attestor.TagState))
	if err != nil {
		return nil, err
	}

	// req.Packets carries the ICS-24 paths to attest (any kind -- commitment
	// or ack -- since the value is read from our own node either way). We hash
	// them ourselves and read each commitment from our own store -- a caller
	// cannot smuggle in a commitment value.
	//
	// ABSENCE (timeout) attestation is deliberately NOT reachable here: the
	// upstream GetAttestationsRequest has no field that could distinguish
	// "attest this value" from "attest there is no value", and inferring the
	// latter from an empty store read is exactly the bug class the absence
	// path must avoid. HTTP's /attest/absence, where the intent is explicit,
	// is the only absence surface.
	compacts := make([]attestor.PacketCompact, 0, len(req.GetPackets()))
	for _, path := range req.GetPackets() {
		commitment, err := a.s.chain.commitment(ctx, path, height)
		if err != nil {
			return nil, fmt.Errorf("cannot verify packet at height %d: %w", height, err)
		}
		compacts = append(compacts, attestor.PacketCompact{
			Path:       keccakPath(path),
			Commitment: commitment,
		})
	}

	resp := &pb.GetAttestationsResponse{
		StateAttestation: &pb.AggregatedAttestation{
			Height:       height,
			Timestamp:    &ts,
			AttestedData: stateData,
			Signatures:   [][]byte{stateSig},
		},
	}

	if len(compacts) > 0 {
		packetData, err := attestor.EncodePackets(height, compacts)
		if err != nil {
			return nil, err
		}
		packetSig, err := attestor.Sign(a.s.key, attestor.Digest(packetData, attestor.TagPacket))
		if err != nil {
			return nil, err
		}
		resp.PacketAttestation = &pb.AggregatedAttestation{
			Height:       height,
			AttestedData: packetData,
			Signatures:   [][]byte{packetSig},
		}
	}

	log.Printf("grpc: attested height=%d ts=%d packets=%d", height, ts, len(compacts))
	return resp, nil
}

func serveGRPC(addr string, s *server) error {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := grpc.NewServer()
	pb.RegisterAggregatorServiceServer(srv, &aggregatorServer{s: s})
	// Both interfaces on one port. AttestationService is what cmd/qbftproofapi
	// speaks and what cosmos/ibc-attestor serves natively, so serving it here
	// makes the two sidecars swappable by address alone -- in both directions.
	// AggregatorService stays for upstream `cosmos-to-eth`, which speaks only
	// that, and which cannot express receipt absence over it.
	apb.RegisterAttestationServiceServer(srv, &attestationServer{s: s})
	log.Printf("attestor gRPC on %s (AttestationService + AggregatorService)", addr)
	return srv.Serve(lis)
}
