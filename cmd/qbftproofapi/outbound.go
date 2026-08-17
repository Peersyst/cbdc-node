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
	"fmt"
	"log"

	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	"github.com/peersyst/cbdc-node/x/qbftclient/attestor"
	"github.com/peersyst/cbdc-node/x/qbftclient/attestor/attestorpb"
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
	height, err := uint64Height(st.SyncInfo.LatestBlockHeight)
	if err != nil {
		return nil, err
	}

	// One attestation covers every packet in the batch: the sidecar derives each
	// path from the packet, reads the commitment from its own cbdc-node at
	// `height`, and refuses anything it cannot verify -- so a bogus sequence
	// fails here, not on-chain.
	stateProof, err := s.attestState(ctx, height)
	if err != nil {
		return nil, err
	}
	packetProof, err := s.attestPackets(ctx, height, packets, attestor.CommitmentKindPacket)
	if err != nil {
		return nil, err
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
	height, err := uint64Height(st.SyncInfo.LatestBlockHeight)
	if err != nil {
		return nil, err
	}

	// CommitmentKindAck keys the path by the packet's DESTINATION client -- the
	// receiver wrote the ack -- the mirror of the commitment keying in outbound
	// recv. The sidecar applies that rule itself; this side only names the kind.
	stateProof, err := s.attestState(ctx, height)
	if err != nil {
		return nil, err
	}
	packetProof, err := s.attestPackets(ctx, height, packets, attestor.CommitmentKindAck)
	if err != nil {
		return nil, err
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
	// A packet destined elsewhere would have its receipt path keyed by another
	// client, giving a signature over a path hash the router never checks — a
	// proof that verifies against nothing. Refuse loudly here instead of letting
	// the relayer retry a permanent mismatch.
	for _, pk := range packets {
		if pk.DestinationClient != s.cfg.cbdcClient {
			return nil, fmt.Errorf("packet %d is destined for client %s, not %s — the attestor cannot attest its receipt absence", pk.Sequence, pk.DestinationClient, s.cfg.cbdcClient)
		}
	}

	st, err := s.cbdc.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("cbdc status: %w", err)
	}
	height, err := uint64Height(st.SyncInfo.LatestBlockHeight)
	if err != nil {
		return nil, err
	}

	// Non-membership travels the SAME call as membership now, distinguished by
	// CommitmentKindReceipt rather than by a side-channel. The sidecar refuses
	// if a receipt actually exists, so an already-delivered packet cannot be
	// refunded here.
	stateProof, err := s.attestState(ctx, height)
	if err != nil {
		return nil, err
	}
	absenceProof, err := s.attestPackets(ctx, height, packets, attestor.CommitmentKindReceipt)
	if err != nil {
		return nil, err
	}

	calldata, err := multicallTimeout(dstClient, stateProof, packets, absenceProof, height)
	if err != nil {
		return nil, err
	}
	return &proofapipb.RelayByTxResponse{Tx: calldata, Address: s.cfg.router.Hex()}, nil
}

// attestState asks the sidecar to sign (height, timestamp) and returns the
// abi.encode(AttestationProof) blob updateClient carries.
//
// The sidecar returns ONE signature because one attestor produces one; the
// contract's threshold check takes a list. Wrapping it as a one-element list is
// correct at 1-of-1 and is exactly the seam an aggregator fills at m-of-n,
// where the same field arrives already carrying several.
func (s *server) attestState(ctx context.Context, height uint64) ([]byte, error) {
	// Read the timestamp ourselves and record it durably BEFORE asking. The
	// attestor is stateless and would happily sign a second, different timestamp
	// for this height, which freezes the light client permanently. See guard.go.
	ts, err := s.blockTimeSeconds(ctx, height)
	if err != nil {
		return nil, fmt.Errorf("cannot verify height %d: %w", height, err)
	}
	if err := s.guardHeight(height, ts); err != nil {
		return nil, err
	}

	resp, err := s.attestor.StateAttestation(ctx, &attestorpb.StateAttestationRequest{Height: height})
	if err != nil {
		return nil, fmt.Errorf("attestor state: %w", err)
	}
	att := resp.GetAttestation()
	if att == nil || len(att.GetSignature()) == 0 {
		return nil, fmt.Errorf("attestor returned no state attestation for height %d", height)
	}

	// Check what was actually SIGNED, not the response's timestamp field, which
	// no signature covers. A mismatch means the attestor and this process are
	// reading different chain state; the signature already exists and cannot be
	// recalled, so refusing to use it is all that is left -- loudly.
	want, err := attestor.EncodeState(height, ts)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(att.GetAttestedData(), want) {
		log.Printf("!!! ALARM: attestor signed a payload for height %d that does not match this node's view", height)
		log.Printf("!!! expected (height=%d timestamp=%d); attestor signed %x", height, ts, att.GetAttestedData())
		log.Printf("!!! stop the corridor and investigate before relaying anything")
		return nil, fmt.Errorf("REFUSING an attestation for height %d: signed payload does not match this node's state", height)
	}

	proof, err := attestor.EncodeProof(att.GetAttestedData(), [][]byte{att.GetSignature()})
	if err != nil {
		return nil, fmt.Errorf("encode state proof: %w", err)
	}
	return proof, nil
}

// attestPackets asks the sidecar to sign a claim of the given kind about the
// given packets, and returns the abi.encode(AttestationProof) blob.
//
// The packets go over the wire as ABI-encoded Packet structs, not as paths: the
// sidecar derives the ICS-24 path from the packet and the kind, so this side
// never chooses which key is read. For CommitmentKindReceipt the claim is
// NON-membership, and the sidecar refuses it outright if a receipt is present.
func (s *server) attestPackets(ctx context.Context, height uint64, packets []channeltypesv2.Packet, kind attestor.CommitmentKind) ([]byte, error) {
	encoded := make([][]byte, 0, len(packets))
	for _, pk := range packets {
		sol := toAttestorPacket(pk)

		// 🔴 A receipt-absence attestation is authority to RELEASE ESCROW, so
		// absence is re-established here from the store with a proof rather than
		// trusting the attestor's app-level query -- which reports a pruned or
		// unanswerable version as "not received". See provenAbsent in guard.go.
		if kind == attestor.CommitmentKindReceipt {
			path, err := attestor.PathForCommitmentType(sol, kind)
			if err != nil {
				return nil, err
			}
			if err := s.provenAbsent(ctx, path, height); err != nil {
				return nil, fmt.Errorf("REFUSING a refund for seq %d at height %d: %w", pk.Sequence, height, err)
			}
		}

		bz, err := attestor.EncodePacket(sol)
		if err != nil {
			return nil, fmt.Errorf("encode packet %d: %w", pk.Sequence, err)
		}
		encoded = append(encoded, bz)
	}

	resp, err := s.attestor.PacketAttestation(ctx, &attestorpb.PacketAttestationRequest{
		Height:         height,
		Packets:        encoded,
		CommitmentType: attestorpb.CommitmentType(kind),
	})
	if err != nil {
		// The sidecar's refusal says WHY -- a value exists where absence was
		// claimed, the height is unproven -- which is the difference between a
		// diagnosable corridor and a silent retry loop.
		return nil, fmt.Errorf("attestor packets (kind %d): %w", kind, err)
	}
	att := resp.GetAttestation()
	if att == nil || len(att.GetSignature()) == 0 {
		return nil, fmt.Errorf("attestor returned no packet attestation for height %d", height)
	}
	proof, err := attestor.EncodeProof(att.GetAttestedData(), [][]byte{att.GetSignature()})
	if err != nil {
		return nil, fmt.Errorf("encode packet proof: %w", err)
	}
	return proof, nil
}

// toAttestorPacket converts the protobuf packet into the shared ABI shape. It
// mirrors toSolPacket in evm.go; the two exist separately because that one
// feeds go-ethereum's router ABI and this one feeds the attestor wire format,
// and coupling them would tie the attestor protocol to the router's calldata.
func toAttestorPacket(pk channeltypesv2.Packet) attestor.SolPacket {
	out := attestor.SolPacket{
		Sequence:         pk.Sequence,
		SourceClient:     pk.SourceClient,
		DestClient:       pk.DestinationClient,
		TimeoutTimestamp: pk.TimeoutTimestamp,
	}
	for _, pl := range pk.Payloads {
		out.Payloads = append(out.Payloads, attestor.SolPayload{
			SourcePort: pl.SourcePort,
			DestPort:   pl.DestinationPort,
			Version:    pl.Version,
			Encoding:   pl.Encoding,
			Value:      pl.Value,
		})
	}
	return out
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
