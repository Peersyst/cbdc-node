package types_test

import (
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	qbfttestutil "github.com/peersyst/cbdc-node/x/qbftclient/testutil"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// State fixtures come from x/qbftclient/testutil for the same reason the header
// builders do: the storage-value encoding has to match the chain exactly, and one
// copy of it is the only way that stays true.
type fixture struct{ qbfttestutil.State }

func newFixture(t *testing.T, slots map[common.Hash][]byte) fixture {
	t.Helper()
	return fixture{qbfttestutil.NewState(t, common.HexToAddress("0x00000000000000000000000000000000cafebabe"), slots)}
}

func (f fixture) storageProof(t *testing.T, slot common.Hash) [][]byte {
	t.Helper()
	return f.State.StorageProof(t, slot)
}

// The packet-commitment path: prove the contract against the header's state root,
// then the commitment slot against that account's storage root.
func TestVerifyStorageValue(t *testing.T) {
	slot := common.HexToHash("0x07")
	want := []byte{0xde, 0xad, 0xbe, 0xef}
	f := newFixture(t, map[common.Hash][]byte{slot: want})

	got, err := types.VerifyStorageValue(f.Root, f.Contract, slot, f.AccountProof, f.storageProof(t, slot))
	if err != nil {
		t.Fatalf("VerifyStorageValue: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("value = %x, want %x", got, want)
	}
}

// Trie leaves hold RLP, which trims leading zeroes — so a caller comparing a padded
// 32-byte commitment against the raw result would mismatch. Pinned so the adapter
// left-pads deliberately rather than by accident.
func TestVerifyStorageValue_TrimsLeadingZeroes(t *testing.T) {
	slot := common.HexToHash("0x01")
	stored := common.HexToHash("0x000000000000000000000000000000000000000000000000000000000000002a")
	f := newFixture(t, map[common.Hash][]byte{slot: stored.Bytes()})

	got, err := types.VerifyStorageValue(f.Root, f.Contract, slot, f.AccountProof, f.storageProof(t, slot))
	if err != nil {
		t.Fatalf("VerifyStorageValue: %v", err)
	}
	if len(got) != 1 || got[0] != 0x2a {
		t.Errorf("value = %x, want 2a — RLP should have trimmed the padding", got)
	}
}

// The case a raw comparison gets wrong: a commitment whose first byte is zero comes
// back 31 bytes, so comparing it to the padded 32-byte value fails. Roughly one
// commitment in 256 — i.e. only ever in production.
func TestVerifyCommitment_LeadingZeroCommitment(t *testing.T) {
	slot := common.HexToHash("0x07")
	want := common.HexToHash("0x00ff112233445566778899aabbccddeeff00112233445566778899aabbccddee")
	f := newFixture(t, map[common.Hash][]byte{slot: want.Bytes()})

	if err := types.VerifyCommitment(f.Root, f.Contract, slot, want, f.AccountProof, f.storageProof(t, slot)); err != nil {
		t.Errorf("commitment with a leading zero byte should verify, got %v", err)
	}
}

func TestVerifyCommitment_Mismatch(t *testing.T) {
	slot := common.HexToHash("0x07")
	stored := common.HexToHash("0x11")
	f := newFixture(t, map[common.Hash][]byte{slot: stored.Bytes()})

	err := types.VerifyCommitment(f.Root, f.Contract, slot, common.HexToHash("0x22"), f.AccountProof, f.storageProof(t, slot))
	if !errors.Is(err, types.ErrCommitmentMismatch) {
		t.Errorf("want ErrCommitmentMismatch, got %v", err)
	}
}

// End to end against the real slot derivation: a packet commitment written at the
// slot solidity-ibc-eureka would use, proved back out of the state trie.
func TestVerifyCommitment_AtDerivedPacketSlot(t *testing.T) {
	const clientID = "qbft-0"
	const sequence = 3

	slot := types.PacketCommitmentSlot(clientID, sequence)
	want := common.HexToHash("0xabcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789")
	f := newFixture(t, map[common.Hash][]byte{slot: want.Bytes()})

	if err := types.VerifyCommitment(f.Root, f.Contract, slot, want, f.AccountProof, f.storageProof(t, slot)); err != nil {
		t.Errorf("packet commitment at its derived slot should verify, got %v", err)
	}
}

func TestVerifyStorageValue_WrongStateRoot(t *testing.T) {
	slot := common.HexToHash("0x07")
	f := newFixture(t, map[common.Hash][]byte{slot: {0x01}})

	_, err := types.VerifyStorageValue(common.HexToHash("0xbad"), f.Contract, slot, f.AccountProof, f.storageProof(t, slot))
	if err == nil {
		t.Fatal("a proof against the wrong state root must not verify")
	}
}

func TestVerifyStorageValue_TamperedProofNode(t *testing.T) {
	slot := common.HexToHash("0x07")
	f := newFixture(t, map[common.Hash][]byte{slot: {0x01}})

	tampered := f.storageProof(t, slot)
	tampered[len(tampered)-1] = append(common.CopyBytes(tampered[len(tampered)-1]), 0x00)

	if _, err := types.VerifyStorageValue(f.Root, f.Contract, slot, f.AccountProof, tampered); err == nil {
		t.Fatal("a tampered proof node must not verify")
	}
}

func TestVerifyStorageValue_AbsentSlot(t *testing.T) {
	present := common.HexToHash("0x07")
	absent := common.HexToHash("0x08")
	f := newFixture(t, map[common.Hash][]byte{present: {0x01}})

	_, err := types.VerifyStorageValue(f.Root, f.Contract, absent, f.AccountProof, f.storageProof(t, absent))
	if !errors.Is(err, types.ErrSlotAbsent) {
		t.Errorf("absent slot should report ErrSlotAbsent, got %v", err)
	}
}

// Non-membership backs the light client's VerifyNonMembership.
func TestVerifyStorageAbsent(t *testing.T) {
	present := common.HexToHash("0x07")
	absent := common.HexToHash("0x08")
	f := newFixture(t, map[common.Hash][]byte{present: {0x01}})

	if err := types.VerifyStorageAbsent(f.Root, f.Contract, absent, f.AccountProof, f.storageProof(t, absent)); err != nil {
		t.Errorf("absence proof should verify, got %v", err)
	}

	err := types.VerifyStorageAbsent(f.Root, f.Contract, present, f.AccountProof, f.storageProof(t, present))
	if !errors.Is(err, types.ErrSlotPresent) {
		t.Errorf("a set slot must not pass an absence check, got %v", err)
	}
}

// A contract with no storage yet — the state a freshly deployed ICS20Transfer is
// in — holds nothing at any slot, and there are no trie nodes to demonstrate it.
// The corridor's first timeout depends on this proving absent rather than erroring.
func TestVerifyStorageAbsent_EmptyStorageTrie(t *testing.T) {
	f := newFixture(t, map[common.Hash][]byte{})
	slot := common.HexToHash("0x07")

	if err := types.VerifyStorageAbsent(f.Root, f.Contract, slot, f.AccountProof, f.storageProof(t, slot)); err != nil {
		t.Errorf("a slot in an empty storage trie must prove absent, got %v", err)
	}
}

// The mirror: nothing can be proved *present* under an empty storage trie.
func TestVerifyStorageValue_EmptyStorageTrie(t *testing.T) {
	f := newFixture(t, map[common.Hash][]byte{})
	slot := common.HexToHash("0x07")

	if _, err := types.VerifyStorageValue(f.Root, f.Contract, slot, f.AccountProof, f.storageProof(t, slot)); err == nil {
		t.Error("nothing can be present under an empty storage trie")
	}
}

func TestVerifyAccount_Absent(t *testing.T) {
	f := newFixture(t, map[common.Hash][]byte{common.HexToHash("0x07"): {0x01}})
	other := common.HexToAddress("0x000000000000000000000000000000000000dead")

	// The proof covers f.Contract, so it cannot establish anything about another
	// account — not even its absence.
	_, err := types.VerifyAccount(f.Root, other, f.AccountProof)
	if err == nil {
		t.Fatal("proving an account the proof does not cover must fail")
	}
}
