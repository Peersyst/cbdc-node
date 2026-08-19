package main

// AttestationService: the interface cosmos/ibc-attestor serves natively, served
// here too so the two sidecars are interchangeable.
//
// WHY THIS EXISTS
//
// cmd/qbftproofapi speaks ONLY this protocol. If the first-party sidecar spoke
// only AggregatorService, then adopting upstream would be a code change and
// backing the adoption out would be a second code change -- the second one made
// during an incident, which is the worst time to edit a money path. With both
// sidecars serving this, cutover and rollback are both a change of address.
//
// The security discipline is unchanged from the HTTP and aggregator paths, and
// tightened in one respect: the caller no longer supplies the ICS-24 path. It
// supplies the PACKET, and the path is derived here from the packet plus the
// requested CommitmentType (see PathForCommitmentType). A caller can therefore
// no longer choose which key is read, only which packet is asked about.

import (
	"context"
	"fmt"
	"log"

	"github.com/peersyst/cbdc-node/x/qbftclient/attestor"
	apb "github.com/peersyst/cbdc-node/x/qbftclient/attestor/attestorpb"
)

// attestationServer adapts the sidecar to ibc_attestor.AttestationService.
type attestationServer struct {
	s *server
}

// StateAttestation signs (height, timestamp) with the timestamp READ FROM THE
// CHAIN. This is the only RPC here that can freeze the light client, so it is
// the only one behind the durable guard.
func (a *attestationServer) StateAttestation(ctx context.Context, req *apb.StateAttestationRequest) (*apb.StateAttestationResponse, error) {
	height := req.GetHeight()
	if height == 0 {
		return nil, fmt.Errorf("height is required")
	}

	ts, err := a.s.chain.blockTimeSeconds(ctx, height)
	if err != nil {
		return nil, fmt.Errorf("cannot verify height %d: %w", height, err)
	}
	// Durable before signing. Two different timestamps for one height is the
	// only path to a terminal freeze, and there is no unfreeze.
	if err := a.s.guard(height, ts); err != nil {
		return nil, err
	}

	data, err := attestor.EncodeState(height, ts)
	if err != nil {
		return nil, err
	}
	sig, err := attestor.Sign(a.s.key, attestor.Digest(data, attestor.TagState))
	if err != nil {
		return nil, err
	}

	log.Printf("grpc: attested state height=%d ts=%d", height, ts)
	return &apb.StateAttestationResponse{Attestation: &apb.Attestation{
		Height:       height,
		Timestamp:    &ts,
		AttestedData: data,
		Signature:    sig,
	}}, nil
}

// PacketAttestation signs a claim about a set of packets at a height. The kind
// of claim is explicit in the request rather than implied by the key, which is
// what lets membership and NON-membership share one call.
func (a *attestationServer) PacketAttestation(ctx context.Context, req *apb.PacketAttestationRequest) (*apb.PacketAttestationResponse, error) {
	height := req.GetHeight()
	if height == 0 {
		return nil, fmt.Errorf("height is required")
	}
	if len(req.GetPackets()) == 0 {
		return nil, fmt.Errorf("at least one packet is required")
	}
	kind := attestor.CommitmentKind(req.GetCommitmentType())

	// The block must exist on our node before its state is worth asking about.
	// For a timeout this also tells the caller the time the router will compare
	// against the packet's deadline, so a premature timeout is visible here
	// rather than as a wasted on-chain revert.
	ts, err := a.s.chain.blockTimeSeconds(ctx, height)
	if err != nil {
		return nil, fmt.Errorf("cannot verify height %d: %w", height, err)
	}

	compacts := make([]attestor.PacketCompact, 0, len(req.GetPackets()))
	for i, raw := range req.GetPackets() {
		pk, err := attestor.DecodePacket(raw)
		if err != nil {
			return nil, fmt.Errorf("packet %d: %w", i, err)
		}
		path, err := attestor.PathForCommitmentType(pk, kind)
		if err != nil {
			return nil, err
		}

		if kind == attestor.CommitmentKindReceipt {
			// Non-membership. Refuse if a value is actually there: attesting
			// absence of a receipt that exists releases escrow for a packet
			// that WAS delivered.
			if err := a.s.chain.provenAbsent(ctx, path, height); err != nil {
				return nil, fmt.Errorf("REFUSING to attest absence for packet seq %d at height %d: %w", pk.Sequence, height, err)
			}
			// Commitment stays zero: {pathHash, bytes32(0)} is exactly what
			// AttestationLightClient.verifyNonMembership demands.
			compacts = append(compacts, attestor.PacketCompact{Path: keccakPath(path)})
			continue
		}

		commitment, err := a.s.chain.commitment(ctx, path, height)
		if err != nil {
			return nil, fmt.Errorf("cannot verify packet seq %d at height %d: %w", pk.Sequence, height, err)
		}
		compacts = append(compacts, attestor.PacketCompact{
			Path:       keccakPath(path),
			Commitment: commitment,
		})
	}

	data, err := attestor.EncodePackets(height, compacts)
	if err != nil {
		return nil, err
	}
	sig, err := attestor.Sign(a.s.key, attestor.Digest(data, attestor.TagPacket))
	if err != nil {
		return nil, err
	}

	log.Printf("grpc: attested %d packet(s) kind=%d at height=%d ts=%d", len(compacts), kind, height, ts)
	return &apb.PacketAttestationResponse{Attestation: &apb.Attestation{
		Height:       height,
		AttestedData: data,
		Signature:    sig,
	}}, nil
}

// LatestHeight reports our own node's tip, so a caller need not carry a second
// connection to cbdc-node just to pick a height to attest at.
func (a *attestationServer) LatestHeight(ctx context.Context, _ *apb.LatestHeightRequest) (*apb.LatestHeightResponse, error) {
	h, err := a.s.chain.latestHeight(ctx)
	if err != nil {
		return nil, fmt.Errorf("latest height: %w", err)
	}
	return &apb.LatestHeightResponse{Height: h}, nil
}
