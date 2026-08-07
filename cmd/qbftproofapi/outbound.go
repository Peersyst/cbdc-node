package main

// Outbound: everything attested OUT OF cbdc-node and delivered TO Besu as
// ICS26Router multicall calldata. Three kinds again: receives of
// cbdc-node-sent packets, plus acks and timeouts of Besu-sent packets (the
// flipped pair). No proof to build — the attestor sidecar attests (state +
// packet membership, or receipt absence) and the AttestationLightClient checks
// signatures. This shim only asks, wraps, and ABI-encodes.

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"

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

// outboundAck returns acknowledgements for packets Besu SENT: cbdc-node wrote
// the ack when it received, and the send commitment on Besu — the entry
// holding the escrow — stays set until ackPacket sees a membership proof of
// that ack. Same attestation trust path as outbound recv, just over the ack
// path (kind 3) instead of the commitment path; the sidecar reads the value
// from its own node either way, so nothing sent here can smuggle one in.
func (s *server) outboundAck(ctx context.Context, req *proofapipb.RelayByTxRequest) (*proofapipb.RelayByTxResponse, error) {
	// The flipped pair puts the cbdc-node side client — the packets'
	// DESTINATION — in src_client_id, and the Besu client to update in
	// dst_client_id.
	srcClient := req.GetSrcClientId()
	if srcClient == "" {
		srcClient = s.cfg.cbdcClient
	}
	dstClient := req.GetDstClientId()
	if dstClient == "" {
		dstClient = s.cfg.besuClient
	}

	packets, acks, err := s.acksFromCosmosTxs(ctx, req.GetSourceTxIds(), srcClient)
	if err != nil {
		return nil, err
	}
	if len(packets) == 0 {
		return nil, fmt.Errorf("no write_acknowledgement events for client %s in the given transactions", srcClient)
	}

	st, err := s.cbdc.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("cbdc status: %w", err)
	}
	height := uint64(st.SyncInfo.LatestBlockHeight)

	paths := make([][]byte, 0, len(packets))
	for _, pk := range packets {
		// The ack is keyed by the packet's DESTINATION client — the receiver
		// wrote it — the mirror of the commitment keying in outbound recv.
		paths = append(paths, attestor.AckPath(pk.DestinationClient, pk.Sequence))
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

	stateProof, err := attestor.EncodeProof(att.GetStateAttestation().GetAttestedData(), att.GetStateAttestation().GetSignatures())
	if err != nil {
		return nil, fmt.Errorf("encode state proof: %w", err)
	}
	packetProof, err := attestor.EncodeProof(att.GetPacketAttestation().GetAttestedData(), att.GetPacketAttestation().GetSignatures())
	if err != nil {
		return nil, fmt.Errorf("encode packet proof: %w", err)
	}

	calldata, err := multicallAck(dstClient, stateProof, packets, acks, packetProof, height)
	if err != nil {
		return nil, err
	}
	return &proofapipb.RelayByTxResponse{Tx: calldata, Address: s.cfg.router.Hex()}, nil
}

// outboundTimeout refunds packets Besu SENT that cbdc-node never received.
// timeout_tx_ids are the ORIGINAL send transactions, which live on Besu (the
// request's dst_chain), so the packets come out of Besu receipts and what
// cbdc-node contributes is only the absence attestation. The router refunds
// only if the trusted timestamp at the attested height is past the packet's
// timeout, so a too-early attestation reverts on delivery and the relayer
// retries — this shim never has to judge "timed out" itself.
func (s *server) outboundTimeout(ctx context.Context, req *proofapipb.RelayByTxRequest) (*proofapipb.RelayByTxResponse, error) {
	rpcCli, err := rpc.DialContext(ctx, s.cfg.besuRPC)
	if err != nil {
		return nil, fmt.Errorf("dial besu: %w", err)
	}
	defer rpcCli.Close()
	eth := ethclient.NewClient(rpcCli)

	// dst_client_id is the flipped pair's name for the Besu side: it is both
	// the client these packets were sent on (their source_client) and the
	// attestation client the updateClient call advances.
	dstClient := req.GetDstClientId()
	if dstClient == "" {
		dstClient = s.cfg.besuClient
	}

	packets, err := s.packetsFromReceipts(ctx, eth, req.GetTimeoutTxIds(), dstClient)
	if err != nil {
		return nil, err
	}
	if len(packets) == 0 {
		return nil, fmt.Errorf("no SendPacket events for client %s in the given transactions", dstClient)
	}
	// The sidecar signs receipt paths keyed by ITS configured cbdc-node client
	// id; a packet destined elsewhere would get a signature over a path hash
	// the router never checks — a proof that verifies against nothing. Refuse
	// loudly here instead of letting the relayer retry a permanent mismatch.
	seqs := make([]uint64, 0, len(packets))
	for _, pk := range packets {
		if pk.DestinationClient != s.cfg.cbdcClient {
			return nil, fmt.Errorf("packet %d is destined for client %s, not %s — the attestor cannot attest its receipt absence", pk.Sequence, pk.DestinationClient, s.cfg.cbdcClient)
		}
		seqs = append(seqs, pk.Sequence)
	}

	st, err := s.cbdc.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("cbdc status: %w", err)
	}
	height := uint64(st.SyncInfo.LatestBlockHeight)

	// The state attestation comes from the same gRPC surface as ever — with no
	// packets requested, so only the updateClient half is signed. The absence
	// half CANNOT come from there: upstream's request has no way to say
	// "attest there is no value", so the sidecar keeps non-membership behind
	// its explicit-intent HTTP endpoint (see cmd/qbftattestor/grpc.go).
	att, err := s.attestor.GetAttestations(ctx, &aggregatorpb.GetAttestationsRequest{Height: height})
	if err != nil {
		return nil, fmt.Errorf("attestor: %w", err)
	}
	if att.GetStateAttestation() == nil {
		return nil, fmt.Errorf("attestor returned no state attestation for height %d", height)
	}
	stateProof, err := attestor.EncodeProof(att.GetStateAttestation().GetAttestedData(), att.GetStateAttestation().GetSignatures())
	if err != nil {
		return nil, fmt.Errorf("encode state proof: %w", err)
	}

	absenceProof, err := s.attestAbsence(ctx, height, seqs)
	if err != nil {
		return nil, err
	}

	calldata, err := multicallTimeout(dstClient, stateProof, packets, absenceProof, height)
	if err != nil {
		return nil, err
	}
	return &proofapipb.RelayByTxResponse{Tx: calldata, Address: s.cfg.router.Hex()}, nil
}

// attestAbsence asks the sidecar's HTTP surface to sign that no receipt exists
// for the given sequences at height. The response's proof is already the full
// abi.encode(AttestationProof) blob — the sidecar wraps absence proofs itself,
// unlike the gRPC path which returns the halves for us to encode.
func (s *server) attestAbsence(ctx context.Context, height uint64, seqs []uint64) ([]byte, error) {
	body, err := json.Marshal(map[string]any{"height": height, "sequences": seqs})
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.attestorHTTP+"/attest/absence", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("attestor absence: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// The refusal body says WHY the attestor declined — a value exists, the
		// height is unproven, etc. — which is the difference between a
		// diagnosable corridor and a silent retry loop. Capped so a misbehaving
		// endpoint cannot stream unboundedly.
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		return nil, fmt.Errorf("attestor refused absence (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out struct {
		Proof string `json:"proof"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("attestor absence response: %w", err)
	}
	proof, err := hex.DecodeString(strings.TrimPrefix(out.Proof, "0x"))
	if err != nil {
		return nil, fmt.Errorf("attestor absence proof hex: %w", err)
	}
	return proof, nil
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

// acksFromCosmosTxs extracts (packet, raw app ack) pairs from the given
// cbdc-node transactions' write_acknowledgement events, keeping packets
// received on destClient — the id the event carries for inbound packets.
// The event's ack attribute is the protobuf Acknowledgement WRAPPER; the
// router expects the raw app ack and recomputes the commitment from it, so
// unwrapping here is what makes verification pass rather than fail. Deduped
// by sequence; acks pair with packets by index.
func (s *server) acksFromCosmosTxs(ctx context.Context, txIDs [][]byte, destClient string) ([]channeltypesv2.Packet, [][]byte, error) {
	seen := map[uint64]bool{}
	var packets []channeltypesv2.Packet
	var acks [][]byte
	for _, id := range txIDs {
		res, err := s.cbdc.Tx(ctx, id, false)
		if err != nil {
			return nil, nil, fmt.Errorf("tx %X: %w", id, err)
		}
		for _, ev := range res.TxResult.Events {
			if ev.Type != "write_acknowledgement" {
				continue
			}
			var pktHex, ackHex string
			for _, a := range ev.Attributes {
				switch a.Key {
				case "encoded_packet_hex":
					pktHex = a.Value
				case "encoded_acknowledgement_hex":
					ackHex = a.Value
				}
			}
			if pktHex == "" || ackHex == "" {
				continue
			}
			bz, err := hex.DecodeString(pktHex)
			if err != nil {
				return nil, nil, fmt.Errorf("tx %X: bad encoded_packet_hex: %w", id, err)
			}
			var pk channeltypesv2.Packet
			if err := pk.Unmarshal(bz); err != nil {
				return nil, nil, fmt.Errorf("tx %X: unmarshal packet: %w", id, err)
			}
			if pk.DestinationClient != destClient || seen[pk.Sequence] {
				continue
			}
			ackBz, err := hex.DecodeString(ackHex)
			if err != nil {
				return nil, nil, fmt.Errorf("tx %X: bad encoded_acknowledgement_hex: %w", id, err)
			}
			var ack channeltypesv2.Acknowledgement
			if err := ack.Unmarshal(ackBz); err != nil {
				return nil, nil, fmt.Errorf("tx %X: unmarshal acknowledgement: %w", id, err)
			}
			// An unexpected count is an error, not a skip: skipping would
			// silently strand that packet's escrow on Besu forever.
			if len(ack.AppAcknowledgements) != 1 {
				return nil, nil, fmt.Errorf("tx %X: expected exactly 1 app ack for seq %d (single-payload rig), got %d", id, pk.Sequence, len(ack.AppAcknowledgements))
			}
			seen[pk.Sequence] = true
			packets = append(packets, pk)
			acks = append(acks, ack.AppAcknowledgements[0])
		}
	}
	return packets, acks, nil
}
