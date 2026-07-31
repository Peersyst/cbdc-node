package main

// Outbound: cbdc-node -> Besu. No proof to build — the attestor sidecar
// attests (state + packet membership) and the AttestationLightClient checks
// signatures. This shim only asks, wraps, and ABI-encodes.

import (
	"context"
	"encoding/hex"
	"fmt"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	"github.com/peersyst/cbdc-node/x/qbftclient/attestor"
	"github.com/peersyst/cbdc-node/x/qbftclient/attestor/aggregatorpb"
	"github.com/peersyst/cbdc-node/x/qbftclient/proofapipb"
)

func (s *server) outbound(ctx context.Context, req *proofapipb.RelayByTxRequest) (*proofapipb.RelayByTxResponse, error) {
	srcClient := req.GetSrcClientId()
	if srcClient == "" {
		srcClient = s.cfg.cbdcClient
	}
	dstClient := req.GetDstClientId()
	if dstClient == "" {
		dstClient = s.cfg.besuClient
	}

	packets, err := s.packetsFromCosmosTxs(ctx, req.GetSourceTxIds(), srcClient)
	if err != nil {
		return nil, err
	}
	if len(packets) == 0 {
		return nil, fmt.Errorf("no send_packet events for client %s in the given transactions", srcClient)
	}

	st, err := s.cbdc.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("cbdc status: %w", err)
	}
	height := uint64(st.SyncInfo.LatestBlockHeight)

	// One attestation covers every packet in the batch: the sidecar reads each
	// commitment from its own cbdc-node at `height` and refuses anything it
	// cannot verify, so a bogus sequence fails here, not on-chain.
	paths := make([][]byte, 0, len(packets))
	for _, pk := range packets {
		paths = append(paths, attestor.CommitmentPath(pk.SourceClient, pk.Sequence))
	}
	att, err := s.attestor.GetAttestations(ctx, &aggregatorpb.GetAttestationsRequest{
		Height:  height,
		Packets: paths,
	})
	if err != nil {
		return nil, fmt.Errorf("attestor: %w", err)
	}
	if att.GetStateAttestation() == nil || att.GetPacketAttestation() == nil {
		return nil, fmt.Errorf("attestor returned incomplete attestations for height %d", height)
	}

	// The light client verifies abi.encode(AttestationProof{data, signatures});
	// the aggregator hands back the two halves unwrapped.
	stateProof, err := attestor.EncodeProof(att.GetStateAttestation().GetAttestedData(), att.GetStateAttestation().GetSignatures())
	if err != nil {
		return nil, fmt.Errorf("encode state proof: %w", err)
	}
	packetProof, err := attestor.EncodeProof(att.GetPacketAttestation().GetAttestedData(), att.GetPacketAttestation().GetSignatures())
	if err != nil {
		return nil, fmt.Errorf("encode packet proof: %w", err)
	}

	calldata, err := multicallRecv(dstClient, stateProof, packets, packetProof, height)
	if err != nil {
		return nil, err
	}

	// The relayer sends this calldata as-is to `address`, which its EVM path
	// requires to be a deployed contract — the router, never the light client:
	// updateClient must route through the client registry.
	return &proofapipb.RelayByTxResponse{Tx: calldata, Address: s.cfg.router.Hex()}, nil
}

// packetsFromCosmosTxs extracts the packets the given cbdc-node transactions
// sent on srcClient, from their send_packet events. Deduped by sequence.
func (s *server) packetsFromCosmosTxs(ctx context.Context, txIDs [][]byte, srcClient string) ([]channeltypesv2.Packet, error) {
	seen := map[uint64]bool{}
	var out []channeltypesv2.Packet
	for _, id := range txIDs {
		res, err := s.cbdc.Tx(ctx, id, false)
		if err != nil {
			return nil, fmt.Errorf("tx %X: %w", id, err)
		}
		for _, ev := range res.TxResult.Events {
			if ev.Type != "send_packet" {
				continue
			}
			var pktHex string
			for _, a := range ev.Attributes {
				if a.Key == "encoded_packet_hex" {
					pktHex = a.Value
				}
			}
			if pktHex == "" {
				continue
			}
			bz, err := hex.DecodeString(pktHex)
			if err != nil {
				return nil, fmt.Errorf("tx %X: bad encoded_packet_hex: %w", id, err)
			}
			var pk channeltypesv2.Packet
			if err := pk.Unmarshal(bz); err != nil {
				return nil, fmt.Errorf("tx %X: unmarshal packet: %w", id, err)
			}
			if pk.SourceClient != srcClient || seen[pk.Sequence] {
				continue
			}
			seen[pk.Sequence] = true
			out = append(out, pk)
		}
	}
	return out, nil
}
