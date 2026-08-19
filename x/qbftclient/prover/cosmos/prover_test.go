package cosmos_test

import (
	"context"
	"strings"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtbytes "github.com/cometbft/cometbft/libs/bytes"
	"github.com/cometbft/cometbft/p2p"
	cryptoproto "github.com/cometbft/cometbft/proto/tendermint/crypto"
	rpcclient "github.com/cometbft/cometbft/rpc/client"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	ics23 "github.com/cosmos/ics23/go"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	"github.com/peersyst/cbdc-node/x/qbftclient/prover/cosmos"
)

const chainID = "cbdc_1449999-1"

// fakeRPC is a CometBFT endpoint whose answers the test dictates.
type fakeRPC struct {
	latest int64
	resp   abci.ResponseQuery
	err    error
}

func (f *fakeRPC) Status(context.Context) (*coretypes.ResultStatus, error) {
	return &coretypes.ResultStatus{
		NodeInfo: p2p.DefaultNodeInfo{Network: chainID},
		SyncInfo: coretypes.SyncInfo{LatestBlockHeight: f.latest},
	}, nil
}

func (f *fakeRPC) ABCIQueryWithOptions(
	_ context.Context, _ string, _ cmtbytes.HexBytes, _ rpcclient.ABCIQueryOptions,
) (*coretypes.ResultABCIQuery, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &coretypes.ResultABCIQuery{Response: f.resp}, nil
}

// validProofOps returns proof ops that ConvertProofs accepts. The contents are not
// checked by anything in this package — the counterparty's light client is what
// verifies them — so a well-formed existence proof is enough.
func validProofOps(t *testing.T) *cryptoproto.ProofOps {
	t.Helper()
	p := &ics23.CommitmentProof{
		Proof: &ics23.CommitmentProof_Exist{
			Exist: &ics23.ExistenceProof{Key: []byte("key"), Value: []byte("value")},
		},
	}
	bz, err := p.Marshal()
	if err != nil {
		t.Fatalf("marshal ics23 proof: %v", err)
	}
	return &cryptoproto.ProofOps{Ops: []cryptoproto.ProofOp{{Type: "ics23:iavl", Key: []byte("key"), Data: bz}}}
}

func newCodec() *codec.ProtoCodec {
	return codec.NewProtoCodec(codectypes.NewInterfaceRegistry())
}

// packetFor builds the one packet every test in this file uses. Both the client
// and the sequence are fixed: no test here varies them, and naming them as
// constants beats threading arguments that only ever take one value.
func packetFor(t *testing.T) channeltypesv2.Packet {
	t.Helper()
	const (
		client   = "07-tendermint-0"
		sequence = uint64(7)
	)
	return channeltypesv2.Packet{
		Sequence:          sequence,
		SourceClient:      client,
		DestinationClient: "qbft-0",
		TimeoutTimestamp:  1_000,
		Payloads: []channeltypesv2.Payload{{
			SourcePort:      "transfer",
			DestinationPort: "transfer",
			Version:         "ics20-1",
			Encoding:        "application/x-solidity-abi",
			Value:           []byte("payload"),
		}},
	}
}

// The latest block cannot be proved against: its app hash is committed in the block
// after it, which does not exist yet.
func TestSettledHeight(t *testing.T) {
	p := cosmos.New(&fakeRPC{latest: 100}, newCodec(), chainID)

	got, err := p.SettledHeight(context.Background())
	if err != nil {
		t.Fatalf("SettledHeight: %v", err)
	}
	if got != 99 {
		t.Errorf("settled height = %d, want 99", got)
	}
}

func TestSettledHeight_ChainTooShort(t *testing.T) {
	p := cosmos.New(&fakeRPC{latest: 1}, newCodec(), chainID)

	if _, err := p.SettledHeight(context.Background()); err == nil {
		t.Error("a chain with no settled height must report an error, not height 0")
	}
}

func TestPacketCommitment(t *testing.T) {
	packet := packetFor(t)

	rpc := &fakeRPC{resp: abci.ResponseQuery{
		Value:    channeltypesv2.CommitPacket(packet),
		Height:   99,
		ProofOps: validProofOps(t),
	}}

	proven, err := cosmos.New(rpc, newCodec(), chainID).PacketCommitment(context.Background(), packet, 99)
	if err != nil {
		t.Fatalf("PacketCommitment: %v", err)
	}
	if len(proven.Proof) == 0 {
		t.Error("proof bytes must be populated")
	}
	// The proof height reported to the counterparty is one above the queried
	// height, because that is the block whose app hash commits to this state.
	if proven.Height.RevisionHeight != 100 {
		t.Errorf("proof height = %d, want 100", proven.Height.RevisionHeight)
	}
}

// The check that saves an operator a signed, paid-for round trip: proving the
// stored commitment while submitting a different packet is rejected on the
// counterparty, long after this tool has exited.
func TestPacketCommitment_PacketDoesNotMatchCommitment(t *testing.T) {
	stored := packetFor(t)
	submitted := packetFor(t)
	submitted.TimeoutTimestamp = 2_000 // same client and sequence, different packet

	rpc := &fakeRPC{resp: abci.ResponseQuery{
		Value:    channeltypesv2.CommitPacket(stored),
		Height:   99,
		ProofOps: validProofOps(t),
	}}

	_, err := cosmos.New(rpc, newCodec(), chainID).PacketCommitment(context.Background(), submitted, 99)
	if err == nil || !strings.Contains(err.Error(), "stale or edited packet") {
		t.Errorf("a packet disagreeing with the stored commitment must be rejected, got %v", err)
	}
}

func TestPacketCommitment_Missing(t *testing.T) {
	packet := packetFor(t)
	rpc := &fakeRPC{resp: abci.ResponseQuery{Height: 99, ProofOps: validProofOps(t)}}

	_, err := cosmos.New(rpc, newCodec(), chainID).PacketCommitment(context.Background(), packet, 99)
	if err == nil || !strings.Contains(err.Error(), "no packet commitment") {
		t.Errorf("a missing commitment must say so, got %v", err)
	}
}

// An app-level failure returns a nil error with a non-zero code. Without an
// explicit check it reads as "no commitment", which sends the operator looking for
// the wrong problem.
func TestQuery_AppLevelFailureIsNotMistakenForAbsence(t *testing.T) {
	packet := packetFor(t)
	rpc := &fakeRPC{resp: abci.ResponseQuery{Code: 18, Log: "height 42 is not available"}}

	_, err := cosmos.New(rpc, newCodec(), chainID).PacketCommitment(context.Background(), packet, 42)
	if err == nil || !strings.Contains(err.Error(), "code 18") {
		t.Errorf("an app-level query failure must surface its code, got %v", err)
	}
}

func TestQuery_MissingProofOps(t *testing.T) {
	packet := packetFor(t)
	rpc := &fakeRPC{resp: abci.ResponseQuery{Value: channeltypesv2.CommitPacket(packet), Height: 99}}

	_, err := cosmos.New(rpc, newCodec(), chainID).PacketCommitment(context.Background(), packet, 99)
	if err == nil || !strings.Contains(err.Error(), "prove=true") {
		t.Errorf("a response with no proof ops must point at the missing prove flag, got %v", err)
	}
}

// A timeout asserts that no receipt was written, so an empty value is the proof,
// not a failure.
func TestPacketReceiptAbsence(t *testing.T) {
	rpc := &fakeRPC{resp: abci.ResponseQuery{Height: 99, ProofOps: validProofOps(t)}}

	proven, err := cosmos.New(rpc, newCodec(), chainID).PacketReceiptAbsence(context.Background(), "qbft-0", 7, 99)
	if err != nil {
		t.Fatalf("PacketReceiptAbsence: %v", err)
	}
	if len(proven.Value) != 0 {
		t.Error("an absence proof must carry no value")
	}
}

// The mirror: claiming a timeout for a packet that was received would be a false
// statement, so it is refused here rather than on the counterparty.
func TestPacketReceiptAbsence_ButItWasReceived(t *testing.T) {
	rpc := &fakeRPC{resp: abci.ResponseQuery{Value: []byte{0x01}, Height: 99, ProofOps: validProofOps(t)}}

	_, err := cosmos.New(rpc, newCodec(), chainID).PacketReceiptAbsence(context.Background(), "qbft-0", 7, 99)
	if err == nil || !strings.Contains(err.Error(), "a timeout would be false") {
		t.Errorf("a written receipt must block a timeout proof, got %v", err)
	}
}

func TestPacketAcknowledgement_Missing(t *testing.T) {
	rpc := &fakeRPC{resp: abci.ResponseQuery{Height: 99, ProofOps: validProofOps(t)}}

	_, err := cosmos.New(rpc, newCodec(), chainID).PacketAcknowledgement(context.Background(), "qbft-0", 7, 99)
	if err == nil || !strings.Contains(err.Error(), "no acknowledgement") {
		t.Errorf("a missing acknowledgement must say so, got %v", err)
	}
}
