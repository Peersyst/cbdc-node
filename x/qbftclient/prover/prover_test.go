package prover_test

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"

	"github.com/peersyst/cbdc-node/x/qbftclient/prover"
	qbfttestutil "github.com/peersyst/cbdc-node/x/qbftclient/testutil"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

const (
	trustingPeriod = 14 * 24 * time.Hour
	maxClockDrift  = 10 * time.Second
)

var contract = common.HexToAddress("0x00000000000000000000000000000000cafebabe")

// fakeChain is a Besu endpoint standing in for a real one: a fixed set of headers
// and one state, enough to exercise everything the prover does with an RPC.
type fakeChain struct {
	headers map[uint64]*ethtypes.Header
	state   qbfttestutil.State
	t       *testing.T
	// calls counts HeaderByNumber requests, so tests can assert the prover is not
	// walking the chain block by block.
	calls int
}

func (c *fakeChain) HeaderByNumber(_ context.Context, height uint64) (*ethtypes.Header, error) {
	c.calls++
	h, ok := c.headers[height]
	if !ok {
		return nil, fmt.Errorf("no header at %d", height)
	}
	return h, nil
}

func (c *fakeChain) ProofAt(_ context.Context, account common.Address, slots []common.Hash, _ uint64) (*prover.AccountProof, error) {
	if account != c.state.Contract {
		return nil, fmt.Errorf("unexpected account %s", account)
	}
	out := &prover.AccountProof{AccountProof: c.state.AccountProof}
	for _, slot := range slots {
		out.StorageProofs = append(out.StorageProofs, c.state.StorageProof(c.t, slot))
	}
	return out, nil
}

// chainWithRotation builds heights 100..110 where the validator set changes at 105:
// blocks up to 104 carry set A, 105 is sealed by A but announces B, and 106 onward
// carry B.
func chainWithRotation(t *testing.T, setA, setB []*ecdsa.PrivateKey, state qbfttestutil.State) *fakeChain {
	t.Helper()

	c := &fakeChain{headers: map[uint64]*ethtypes.Header{}, state: state, t: t}
	for h := uint64(100); h <= 110; h++ {
		signers, carried := setA, qbfttestutil.Validators(setA)
		switch {
		case h == 105:
			// The rotation block: sealed by the outgoing set, announcing the new one.
			carried = qbfttestutil.Validators(setB)
		case h > 105:
			signers, carried = setB, qbfttestutil.Validators(setB)
		}
		c.headers[h] = qbfttestutil.SealedHeader(t, signers, qbfttestutil.HeaderOpts{
			Height: h, Time: 1_000 + h, Seals: 3, Carried: carried, StateRoot: state.Root,
		})
	}
	return c
}

func TestHeaderMessage(t *testing.T) {
	keys := qbfttestutil.Keys(t, 4)
	state := qbfttestutil.NewState(t, contract, map[common.Hash][]byte{})
	chain := chainWithRotation(t, keys, keys, state)

	msg, err := prover.New(chain, contract).HeaderMessage(context.Background(), 101)
	if err != nil {
		t.Fatalf("HeaderMessage: %v", err)
	}

	// The message must decode back to the same block the chain served.
	decoded, err := msg.EthHeader()
	if err != nil {
		t.Fatalf("EthHeader: %v", err)
	}
	if decoded.Number.Uint64() != 101 {
		t.Errorf("height = %d, want 101", decoded.Number)
	}
}

// The common case: nothing changed, so one header carries the client all the way.
func TestUpdateChain_NoSetChange(t *testing.T) {
	keys := qbfttestutil.Keys(t, 4)
	state := qbfttestutil.NewState(t, contract, map[common.Hash][]byte{})
	chain := chainWithRotation(t, keys, keys, state)

	got, err := prover.New(chain, contract).UpdateChain(
		context.Background(), qbfttestutil.Validators(keys), 100, 104)
	if err != nil {
		t.Fatalf("UpdateChain: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d headers, want 1", len(got))
	}
	if chain.calls > 2 {
		t.Errorf("took %d header fetches for an unchanged set; should be a single probe", chain.calls)
	}
}

// The case that makes this function exist: a set change between the trusted height
// and the target cannot be skipped, because the client checks each header against
// the set the previous one carried. The produced chain must verify link by link.
func TestUpdateChain_AcrossSetChange(t *testing.T) {
	setA := qbfttestutil.Keys(t, 4)
	setB := append(append([]*ecdsa.PrivateKey{}, setA[:2]...), qbfttestutil.Keys(t, 2)...)
	state := qbfttestutil.NewState(t, contract, map[common.Hash][]byte{})
	chain := chainWithRotation(t, setA, setB, state)

	got, err := prover.New(chain, contract).UpdateChain(
		context.Background(), qbfttestutil.Validators(setA), 100, 110)
	if err != nil {
		t.Fatalf("UpdateChain: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d headers, want 2 (the rotation block and the target)", len(got))
	}

	// Replay the chain exactly as the light client would.
	trusted := types.TrustedState{
		Height:     100,
		Timestamp:  time.Unix(1_100, 0).UTC(),
		Validators: qbfttestutil.Validators(setA),
	}
	for i, msg := range got {
		h, err := msg.EthHeader()
		if err != nil {
			t.Fatalf("header %d: %v", i, err)
		}
		//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
		now := time.Unix(int64(h.Time), 0).UTC()
		if err := types.VerifyHeader(trusted, h, now, trustingPeriod, maxClockDrift); err != nil {
			t.Fatalf("header %d (height %d) does not verify against the previous set: %v", i, h.Number, err)
		}
		if trusted, err = types.NextTrustedState(h); err != nil {
			t.Fatalf("advancing after header %d: %v", i, err)
		}
	}

	if trusted.Height != 110 {
		t.Errorf("chain ended at height %d, want 110", trusted.Height)
	}
	// The set must have rotated to B by the end.
	if got, want := trusted.Validators, qbfttestutil.Validators(setB); !equalAddrs(got, want) {
		t.Errorf("final set = %v, want %v", got, want)
	}
}

func TestUpdateChain_RejectsBackwardsTarget(t *testing.T) {
	keys := qbfttestutil.Keys(t, 4)
	state := qbfttestutil.NewState(t, contract, map[common.Hash][]byte{})
	chain := chainWithRotation(t, keys, keys, state)

	if _, err := prover.New(chain, contract).UpdateChain(
		context.Background(), qbfttestutil.Validators(keys), 105, 105); err == nil {
		t.Error("a target at or below the trusted height must be rejected")
	}
}

// End to end: the proof the prover produces must satisfy the verifier the client
// uses. This is the pairing DEC-7 exists to protect — one package, one test.
func TestPacketCommitmentProof_VerifiesAgainstTheClient(t *testing.T) {
	const clientID = "qbft-0"
	const sequence = 7

	commitment := common.HexToHash("0x00ddeeff00112233445566778899aabbccddeeff00112233445566778899aabb")
	slot := types.PacketCommitmentSlot(clientID, sequence)

	keys := qbfttestutil.Keys(t, 4)
	state := qbfttestutil.NewState(t, contract, map[common.Hash][]byte{slot: commitment.Bytes()})
	chain := chainWithRotation(t, keys, keys, state)

	proof, err := prover.New(chain, contract).PacketCommitmentProof(context.Background(), clientID, sequence, 101)
	if err != nil {
		t.Fatalf("PacketCommitmentProof: %v", err)
	}

	if err := types.VerifyCommitment(
		state.Root, contract, slot, commitment,
		proof.AccountProof, proof.StorageProof,
	); err != nil {
		t.Errorf("the prover's proof must satisfy the client's verifier: %v", err)
	}
}

// An unwritten receipt is what a timeout asserts, so its absence proof has to work.
func TestPacketReceiptProof_ProvesAbsence(t *testing.T) {
	const clientID = "qbft-0"
	const sequence = 7

	keys := qbfttestutil.Keys(t, 4)
	state := qbfttestutil.NewState(t, contract, map[common.Hash][]byte{})
	chain := chainWithRotation(t, keys, keys, state)

	proof, err := prover.New(chain, contract).PacketReceiptProof(context.Background(), clientID, sequence, 101)
	if err != nil {
		t.Fatalf("PacketReceiptProof: %v", err)
	}

	if err := types.VerifyStorageAbsent(
		state.Root, contract, types.PacketReceiptSlot(clientID, sequence),
		proof.AccountProof, proof.StorageProof,
	); err != nil {
		t.Errorf("an unwritten receipt must prove absent: %v", err)
	}
}

func equalAddrs(a, b []common.Address) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
