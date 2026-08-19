package types

import (
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb/memorydb"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/trie"
)

var (
	// ErrAccountAbsent is returned when the account proof proves the account is not
	// in the state trie. It is an error for a membership proof and the expected
	// outcome for a non-membership one.
	ErrAccountAbsent = errors.New("qbft: account absent from the state trie")
	// ErrSlotAbsent is returned when the storage proof proves the slot is unset.
	ErrSlotAbsent = errors.New("qbft: storage slot absent")
	// ErrSlotPresent is returned when a non-membership check finds a value.
	ErrSlotPresent = errors.New("qbft: storage slot is set")
	// ErrCommitmentMismatch is returned when a proven slot holds a value other than
	// the one expected.
	ErrCommitmentMismatch = errors.New("qbft: commitment mismatch")
)

// VerifyAccount proves the account at addr against a block's state root and returns
// it. The proof is the `accountProof` array of an eth_getProof response, each entry
// an RLP-encoded trie node.
func VerifyAccount(stateRoot common.Hash, addr common.Address, accountProof [][]byte) (*ethtypes.StateAccount, error) {
	blob, err := verifyMPT(stateRoot, crypto.Keccak256(addr.Bytes()), accountProof)
	if err != nil {
		return nil, fmt.Errorf("qbft: account proof: %w", err)
	}
	if blob == nil {
		return nil, fmt.Errorf("%w: %s", ErrAccountAbsent, addr)
	}

	var acc ethtypes.StateAccount
	if err := rlp.DecodeBytes(blob, &acc); err != nil {
		return nil, fmt.Errorf("qbft: decoding account %s: %w", addr, err)
	}
	return &acc, nil
}

// VerifyStorage proves slot against an account's storage root and returns the stored
// value.
//
// The value comes back exactly as the chain stored it: leading zeroes trimmed, then
// RLP-encoded into the leaf (geth: core/state/state_object.go:340,385 —
// rlp(common.TrimLeftZeroes(value))). A 32-byte word therefore arrives shorter than
// 32 bytes whenever it has leading zeroes, so a caller comparing against a padded
// commitment must left-pad this result rather than compare it raw.
func VerifyStorage(storageRoot, slot common.Hash, storageProof [][]byte) ([]byte, error) {
	blob, err := verifyMPT(storageRoot, crypto.Keccak256(slot.Bytes()), storageProof)
	if err != nil {
		return nil, fmt.Errorf("qbft: storage proof: %w", err)
	}
	if blob == nil {
		return nil, fmt.Errorf("%w: %s", ErrSlotAbsent, slot)
	}

	var value []byte
	if err := rlp.DecodeBytes(blob, &value); err != nil {
		return nil, fmt.Errorf("qbft: decoding storage value at %s: %w", slot, err)
	}
	return value, nil
}

// VerifyStorageValue is the two-step form the light client uses: prove the account
// against the header's state root, then prove the slot against that account's
// storage root. Splitting it any other way would let a caller verify a slot against
// a storage root nobody proved.
func VerifyStorageValue(
	stateRoot common.Hash,
	addr common.Address,
	slot common.Hash,
	accountProof, storageProof [][]byte,
) ([]byte, error) {
	acc, err := VerifyAccount(stateRoot, addr, accountProof)
	if err != nil {
		return nil, err
	}
	return VerifyStorage(acc.Root, slot, storageProof)
}

// VerifyCommitment proves that the 32-byte word at slot equals want.
//
// This is the form the light client should use, and the reason it exists rather
// than leaving callers to compare VerifyStorageValue's result themselves: the trie
// stores values with leading zeroes trimmed, so a raw comparison against a padded
// commitment mismatches whenever the commitment happens to start with a zero byte —
// roughly one time in 256, and only in production.
func VerifyCommitment(
	stateRoot common.Hash,
	addr common.Address,
	slot, want common.Hash,
	accountProof, storageProof [][]byte,
) error {
	value, err := VerifyStorageValue(stateRoot, addr, slot, accountProof, storageProof)
	if err != nil {
		return err
	}

	if got := common.BytesToHash(value); got != want {
		return fmt.Errorf("%w: slot %s holds %s, want %s", ErrCommitmentMismatch, slot, got, want)
	}
	return nil
}

// VerifyStorageAbsent proves that slot holds no value under the account at addr.
// This backs the light client's non-membership check.
func VerifyStorageAbsent(
	stateRoot common.Hash,
	addr common.Address,
	slot common.Hash,
	accountProof, storageProof [][]byte,
) error {
	acc, err := VerifyAccount(stateRoot, addr, accountProof)
	if err != nil {
		// An absent account trivially has no storage, so that is a valid proof of
		// absence rather than a failure.
		if errors.Is(err, ErrAccountAbsent) {
			return nil
		}
		return err
	}

	// An account with an empty storage trie holds nothing at any slot, and there
	// are no nodes to walk to show it — trie.VerifyProof would fail looking for a
	// root that was never written. This is the state a freshly deployed contract is
	// in, so it is the first timeout's proof, not an exotic case.
	if acc.Root == ethtypes.EmptyRootHash {
		return nil
	}

	blob, err := verifyMPT(acc.Root, crypto.Keccak256(slot.Bytes()), storageProof)
	if err != nil {
		return fmt.Errorf("qbft: storage proof: %w", err)
	}
	if blob != nil {
		return fmt.Errorf("%w: %s", ErrSlotPresent, slot)
	}
	return nil
}

// verifyMPT walks a Merkle-Patricia proof for key under root. It returns a nil value
// with a nil error when the proof establishes the key's absence — trie.VerifyProof's
// convention, preserved here so membership and non-membership share one path.
//
// Proof nodes are staged in a fresh in-memory store keyed by their keccak256 hash,
// which is how the trie walker looks them up; anything the walk does not reach is
// simply never read.
func verifyMPT(root common.Hash, key []byte, nodes [][]byte) ([]byte, error) {
	db := memorydb.New()
	for i, n := range nodes {
		if err := db.Put(crypto.Keccak256(n), n); err != nil {
			return nil, fmt.Errorf("staging proof node %d: %w", i, err)
		}
	}
	return trie.VerifyProof(root, key, db)
}
