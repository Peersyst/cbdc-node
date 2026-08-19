// Package relaytx assembles the unsigned message sequence that delivers proven
// Besu state to cbdc-node: the MsgUpdateClient chain that makes the proof
// height trusted, followed by the packet message the proof supports.
//
// It exists so cmd/qbftrelay (the one-shot CLI) and cmd/qbftproofapi (the
// service cosmos/ibc-relayer calls) share one implementation instead of two
// drifting copies. It combines prover (which stays free of ibc-go) with msgs
// (which stays free of the prover), which is why it is its own package rather
// than an addition to either.
package relaytx

import (
	"context"
	"fmt"

	"github.com/ethereum/go-ethereum/common"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	"github.com/peersyst/cbdc-node/x/qbftclient/prover"
	"github.com/peersyst/cbdc-node/x/qbftclient/prover/msgs"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// UpdateMsgs builds the MsgUpdateClient chain that advances clientID from
// trusted to target.
//
// The set the client trusts is the set carried by the header it last verified,
// so it is read from the counterparty rather than passed in — it cannot
// disagree with the chain.
func UpdateMsgs(
	ctx context.Context,
	chain prover.ChainReader,
	contract common.Address,
	clientID string,
	trusted, target uint64,
	signer string,
) ([]sdk.Msg, error) {
	trustedHeader, err := chain.HeaderByNumber(ctx, trusted)
	if err != nil {
		return nil, fmt.Errorf("relaytx: fetching trusted header %d: %w", trusted, err)
	}
	trustedSet, err := types.HeaderValidators(trustedHeader)
	if err != nil {
		return nil, err
	}
	headers, err := prover.New(chain, contract).UpdateChain(ctx, trustedSet, trusted, target)
	if err != nil {
		return nil, err
	}
	return msgs.UpdateClientChain(clientID, headers, signer)
}

// RecvMsgs builds one MsgRecvPacket per packet, each proved out of the
// counterparty contract's storage at target.
//
// target must be a height the client is (about to be) updated to: every proof
// is verified against that consensus state's storage root, so callers pair
// this with UpdateMsgs to the same height, updates first.
func RecvMsgs(
	ctx context.Context,
	chain prover.ChainReader,
	contract common.Address,
	cdc codec.BinaryCodec,
	packets []channeltypesv2.Packet,
	target uint64,
	signer string,
) ([]sdk.Msg, error) {
	p := prover.New(chain, contract)
	out := make([]sdk.Msg, 0, len(packets))
	for _, packet := range packets {
		// The commitment lives in the SOURCE client's store — the sender wrote
		// it — which on this leg is the counterparty's client for cbdc-node.
		proof, err := p.PacketCommitmentProof(ctx, packet.SourceClient, packet.Sequence, target)
		if err != nil {
			return nil, fmt.Errorf("relaytx: proving packet %d: %w", packet.Sequence, err)
		}
		msg, err := msgs.RecvPacket(cdc, packet, proof, target, signer)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, nil
}

// AckMsgs builds one MsgAcknowledgement per packet, each acknowledgement
// proved PRESENT in the counterparty contract's storage at target — which is
// what clears the send commitment on this chain for a packet the counterparty
// received (and refunds on an error ack).
//
// acks[i] is the RAW app acknowledgement for packets[i], i.e. one element of
// the counterparty WriteAcknowledgement event's acknowledgements array — NOT
// the protobuf Acknowledgement wrapper. ibc-go recomputes the ack commitment
// (sha256(0x02 || sha256(ack))) itself and checks the proof against it, so a
// wrong ack fails verification rather than clearing the commitment.
func AckMsgs(
	ctx context.Context,
	chain prover.ChainReader,
	contract common.Address,
	cdc codec.BinaryCodec,
	packets []channeltypesv2.Packet,
	acks [][]byte,
	target uint64,
	signer string,
) ([]sdk.Msg, error) {
	if len(acks) != len(packets) {
		return nil, fmt.Errorf("relaytx: %d packets but %d acks", len(packets), len(acks))
	}
	p := prover.New(chain, contract)
	out := make([]sdk.Msg, 0, len(packets))
	for i, packet := range packets {
		// The ack lives in the DESTINATION client's store — the receiver wrote
		// it — the mirror of RecvMsgs' source-client keying.
		proof, err := p.PacketAckProof(ctx, packet.DestinationClient, packet.Sequence, target)
		if err != nil {
			return nil, fmt.Errorf("relaytx: proving ack %d: %w", packet.Sequence, err)
		}
		ack := channeltypesv2.Acknowledgement{AppAcknowledgements: [][]byte{acks[i]}}
		msg, err := msgs.Acknowledgement(cdc, packet, ack, proof, target, signer)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, nil
}

// TimeoutMsgs builds one MsgTimeout per packet, each proving the packet's
// receipt is ABSENT from the counterparty contract's storage at target — which
// is what entitles this chain to refund its own escrow. Like the ack, the
// receipt is keyed by the DESTINATION client, because that is the store it
// would have been written into.
//
// The absence proof only says "not received AS OF target"; what makes the
// refund safe is ibc-go additionally requiring target's consensus timestamp to
// be past the packet's timeout, after which the receipt can never legally
// appear. Callers therefore pair this with UpdateMsgs to a target the
// counterparty has already lived past the timeout at, or the message is
// rejected on delivery.
func TimeoutMsgs(
	ctx context.Context,
	chain prover.ChainReader,
	contract common.Address,
	cdc codec.BinaryCodec,
	packets []channeltypesv2.Packet,
	target uint64,
	signer string,
) ([]sdk.Msg, error) {
	p := prover.New(chain, contract)
	out := make([]sdk.Msg, 0, len(packets))
	for _, packet := range packets {
		proof, err := p.PacketReceiptProof(ctx, packet.DestinationClient, packet.Sequence, target)
		if err != nil {
			return nil, fmt.Errorf("relaytx: proving receipt absence for %d: %w", packet.Sequence, err)
		}
		msg, err := msgs.Timeout(cdc, packet, proof, target, signer)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, nil
}
