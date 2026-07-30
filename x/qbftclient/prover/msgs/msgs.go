// Package msgs assembles the unsigned Cosmos messages that carry a QBFT prover's
// output onto cbdc-node.
//
// It is separate from the prover itself so that the prover — which produces the
// headers and proofs the light client verifies — stays free of ibc-go, the same way
// x/qbftclient/types does. An ibc-go version bump then touches this package and
// nothing that decides whether a proof is valid.
//
// Nothing here signs. Following cmd/v2relay, messages are built unsigned and handed
// to the chain's own tooling to sign and broadcast, which keeps key custody out of
// the relaying path entirely (DEC-7).
package msgs

import (
	"fmt"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// ProofHeight wraps a Besu block number as the height a proof is anchored to.
// Revision is always zero — QBFT has no revision concept.
func ProofHeight(blockNumber uint64) clienttypes.Height {
	return clienttypes.NewHeight(0, blockNumber)
}

// UpdateClient builds the message that advances a QBFT client by one header.
func UpdateClient(clientID string, header *types.Header, signer string) (*clienttypes.MsgUpdateClient, error) {
	if err := header.ValidateBasic(); err != nil {
		return nil, err
	}
	msg, err := clienttypes.NewMsgUpdateClient(clientID, header, signer)
	if err != nil {
		return nil, fmt.Errorf("msgs: building MsgUpdateClient: %w", err)
	}
	return msg, nil
}

// UpdateClientChain builds one MsgUpdateClient per header, preserving order.
//
// Order is not cosmetic: each header is verified against the validator set the
// previous one carried, so submitting them out of order fails, and dropping one in
// the middle fails every header after it.
func UpdateClientChain(clientID string, headers []*types.Header, signer string) ([]sdk.Msg, error) {
	out := make([]sdk.Msg, 0, len(headers))
	for i, h := range headers {
		msg, err := UpdateClient(clientID, h, signer)
		if err != nil {
			return nil, fmt.Errorf("msgs: header %d of %d: %w", i+1, len(headers), err)
		}
		out = append(out, msg)
	}
	return out, nil
}

// RecvPacket builds the message that delivers a packet proved out of the
// counterparty's storage.
//
// proofHeight must be a height the client has already been updated to; the proof is
// verified against that consensus state's storage root, so a proof read at a height
// the client has not seen is rejected rather than queued.
func RecvPacket(
	cdc codec.BinaryCodec,
	packet channeltypesv2.Packet,
	proof *types.StorageProof,
	proofHeight uint64,
	signer string,
) (*channeltypesv2.MsgRecvPacket, error) {
	bz, err := marshalProof(cdc, proof)
	if err != nil {
		return nil, err
	}
	return channeltypesv2.NewMsgRecvPacket(packet, bz, ProofHeight(proofHeight), signer), nil
}

// Acknowledgement builds the message that returns an acknowledgement proved out of
// the counterparty's storage.
func Acknowledgement(
	cdc codec.BinaryCodec,
	packet channeltypesv2.Packet,
	ack channeltypesv2.Acknowledgement,
	proof *types.StorageProof,
	proofHeight uint64,
	signer string,
) (*channeltypesv2.MsgAcknowledgement, error) {
	bz, err := marshalProof(cdc, proof)
	if err != nil {
		return nil, err
	}
	return channeltypesv2.NewMsgAcknowledgement(packet, ack, bz, ProofHeight(proofHeight), signer), nil
}

// Timeout builds the message that refunds a packet the counterparty never received.
//
// The proof here is one of *absence*: that no receipt was written for the packet.
// A freshly deployed IBC contract has an empty storage trie, so that proof can
// legitimately carry no storage nodes at all.
func Timeout(
	cdc codec.BinaryCodec,
	packet channeltypesv2.Packet,
	proof *types.StorageProof,
	proofHeight uint64,
	signer string,
) (*channeltypesv2.MsgTimeout, error) {
	bz, err := marshalProof(cdc, proof)
	if err != nil {
		return nil, err
	}
	return channeltypesv2.NewMsgTimeout(packet, bz, ProofHeight(proofHeight), signer), nil
}

func marshalProof(cdc codec.BinaryCodec, proof *types.StorageProof) ([]byte, error) {
	if proof == nil {
		return nil, fmt.Errorf("msgs: nil storage proof")
	}
	if err := proof.Validate(); err != nil {
		return nil, err
	}
	bz, err := cdc.Marshal(proof)
	if err != nil {
		return nil, fmt.Errorf("msgs: marshalling storage proof: %w", err)
	}
	return bz, nil
}
