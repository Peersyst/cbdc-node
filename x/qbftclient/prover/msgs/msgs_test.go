package msgs_test

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	"github.com/peersyst/cbdc-node/x/qbftclient"
	"github.com/peersyst/cbdc-node/x/qbftclient/prover/msgs"
	qbfttestutil "github.com/peersyst/cbdc-node/x/qbftclient/testutil"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

const signer = "cbdc1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"

var contract = common.HexToAddress("0x00000000000000000000000000000000cafebabe")

func newCodec() *codec.ProtoCodec {
	registry := codectypes.NewInterfaceRegistry()
	qbftclient.RegisterInterfaces(registry)
	return codec.NewProtoCodec(registry)
}

func headerMsg(t *testing.T, height uint64) *types.Header {
	t.Helper()
	keys := qbfttestutil.Keys(t, 4)
	h := qbfttestutil.SealedHeader(t, keys, qbfttestutil.HeaderOpts{Height: height, Time: 1_000 + height, Seals: 3})
	return &types.Header{RlpHeader: qbfttestutil.RLP(t, h)}
}

// The header must survive being packed into an Any and unpacked again — that is the
// path the chain actually takes, and a registration mistake shows up nowhere else.
func TestUpdateClient_RoundTripsThroughAny(t *testing.T) {
	cdc := newCodec()
	original := headerMsg(t, 101)

	msg, err := msgs.UpdateClient("qbft-0", original, signer)
	if err != nil {
		t.Fatalf("UpdateClient: %v", err)
	}
	if msg.ClientId != "qbft-0" || msg.Signer != signer {
		t.Errorf("client id / signer not carried through: %q %q", msg.ClientId, msg.Signer)
	}

	bz, err := cdc.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded clienttypes.MsgUpdateClient
	if err := cdc.Unmarshal(bz, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	unpacked, err := clienttypes.UnpackClientMessage(decoded.ClientMessage)
	if err != nil {
		t.Fatalf("unpack client message: %v", err)
	}
	header, ok := unpacked.(*types.Header)
	if !ok {
		t.Fatalf("unpacked %T, want *types.Header", unpacked)
	}
	if string(header.RlpHeader) != string(original.RlpHeader) {
		t.Error("header RLP changed across the round trip")
	}
}

func TestUpdateClient_RejectsMalformedHeader(t *testing.T) {
	if _, err := msgs.UpdateClient("qbft-0", &types.Header{RlpHeader: []byte{0x01, 0x02}}, signer); err == nil {
		t.Error("a header that cannot decode must be rejected before it is submitted")
	}
}

// Order is load-bearing: each header is verified against the set the previous one
// carried, so the messages must come out in the order the prover produced them.
func TestUpdateClientChain_PreservesOrder(t *testing.T) {
	headers := []*types.Header{headerMsg(t, 101), headerMsg(t, 105), headerMsg(t, 110)}

	out, err := msgs.UpdateClientChain("qbft-0", headers, signer)
	if err != nil {
		t.Fatalf("UpdateClientChain: %v", err)
	}
	if len(out) != len(headers) {
		t.Fatalf("got %d messages, want %d", len(out), len(headers))
	}

	for i, m := range out {
		msg, ok := m.(*clienttypes.MsgUpdateClient)
		if !ok {
			t.Fatalf("message %d is %T", i, m)
		}
		unpacked, err := clienttypes.UnpackClientMessage(msg.ClientMessage)
		if err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
		if string(unpacked.(*types.Header).RlpHeader) != string(headers[i].RlpHeader) {
			t.Errorf("message %d carries the wrong header", i)
		}
	}
}

// The proof bytes in a MsgRecvPacket must unmarshal back into a proof that the
// light client's verifier accepts. This is the seam between the prover and the
// chain, and nothing else exercises it.
func TestRecvPacket_ProofSurvivesAndVerifies(t *testing.T) {
	cdc := newCodec()

	const clientID = "qbft-0"
	const sequence = 7
	commitment := common.HexToHash("0x00ddeeff00112233445566778899aabbccddeeff00112233445566778899aabb")
	slot := types.PacketCommitmentSlot(clientID, sequence)
	state := qbfttestutil.NewState(t, contract, map[common.Hash][]byte{slot: commitment.Bytes()})

	proof := &types.StorageProof{
		AccountProof: state.AccountProof,
		StorageProof: state.StorageProof(t, slot),
	}

	packet := channeltypesv2.Packet{
		Sequence:          sequence,
		SourceClient:      clientID,
		DestinationClient: "07-tendermint-0",
	}

	msg, err := msgs.RecvPacket(cdc, packet, proof, 101, signer)
	if err != nil {
		t.Fatalf("RecvPacket: %v", err)
	}
	if msg.ProofHeight != clienttypes.NewHeight(0, 101) {
		t.Errorf("proof height = %s, want 0-101", msg.ProofHeight)
	}

	var decoded types.StorageProof
	if err := cdc.Unmarshal(msg.ProofCommitment, &decoded); err != nil {
		t.Fatalf("unmarshal proof: %v", err)
	}
	if err := types.VerifyCommitment(
		state.Root, contract, slot, commitment,
		decoded.AccountProof, decoded.StorageProof,
	); err != nil {
		t.Errorf("the proof carried in the message must still verify: %v", err)
	}
}

// A timeout asserts an unwritten receipt, and a freshly deployed contract has an
// empty storage trie — so the absence proof carries no storage nodes and must
// still be accepted here.
func TestTimeout_AcceptsEmptyStorageProof(t *testing.T) {
	cdc := newCodec()
	state := qbfttestutil.NewState(t, contract, map[common.Hash][]byte{})
	slot := types.PacketReceiptSlot("qbft-0", 1)

	proof := &types.StorageProof{
		AccountProof: state.AccountProof,
		StorageProof: state.StorageProof(t, slot),
	}

	msg, err := msgs.Timeout(cdc, channeltypesv2.Packet{Sequence: 1, SourceClient: "qbft-0"}, proof, 101, signer)
	if err != nil {
		t.Fatalf("Timeout: %v", err)
	}

	var decoded types.StorageProof
	if err := cdc.Unmarshal(msg.ProofUnreceived, &decoded); err != nil {
		t.Fatalf("unmarshal proof: %v", err)
	}
	if err := types.VerifyStorageAbsent(
		state.Root, contract, slot, decoded.AccountProof, decoded.StorageProof,
	); err != nil {
		t.Errorf("the absence proof carried in the message must still verify: %v", err)
	}
}

func TestRecvPacket_RejectsProofWithoutAccountHalf(t *testing.T) {
	cdc := newCodec()

	_, err := msgs.RecvPacket(cdc, channeltypesv2.Packet{Sequence: 1}, &types.StorageProof{}, 101, signer)
	if err == nil {
		t.Error("a proof with no account half must be rejected before submission")
	}

	if _, err := msgs.RecvPacket(cdc, channeltypesv2.Packet{Sequence: 1}, nil, 101, signer); err == nil {
		t.Error("a nil proof must be rejected")
	}
}
