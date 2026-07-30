// Package testutil builds synthetic Besu/QBFT material — sealed headers and
// Merkle-Patricia state proofs — for tests of the light client and, later, of the
// proof constructor that feeds it.
//
// Both sides of the corridor have to agree on these encodings byte for byte, so
// they are produced in one place rather than rebuilt per test.
package testutil

import (
	"crypto/ecdsa"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/ethereum/go-ethereum/triedb"

	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// Keys generates n validator keys.
func Keys(t *testing.T, n int) []*ecdsa.PrivateKey {
	t.Helper()
	keys := make([]*ecdsa.PrivateKey, n)
	for i := range keys {
		k, err := crypto.GenerateKey()
		if err != nil {
			t.Fatalf("generate key: %v", err)
		}
		keys[i] = k
	}
	return keys
}

// Validators returns the addresses behind keys, in order.
func Validators(keys []*ecdsa.PrivateKey) []common.Address {
	out := make([]common.Address, len(keys))
	for i, k := range keys {
		out[i] = crypto.PubkeyToAddress(k.PublicKey)
	}
	return out
}

// HeaderOpts configures a synthetic header.
type HeaderOpts struct {
	// Height is the block number.
	Height uint64
	// Time is the block timestamp, in seconds.
	Time uint64
	// Seals is how many of Signers seal the header. Defaults to all of them.
	Seals int
	// Carried, when set, is the validator set the header announces. Defaults to
	// the signing set; setting it to something else makes the header a rotation
	// block.
	Carried []common.Address
	// StateRoot is the block's state root, which membership proofs anchor to.
	StateRoot common.Hash
}

// SealedHeader builds a QBFT header sealed by signers.
func SealedHeader(t *testing.T, signers []*ecdsa.PrivateKey, opts HeaderOpts) *ethtypes.Header {
	t.Helper()

	seals := opts.Seals
	if seals == 0 {
		seals = len(signers)
	}
	carried := opts.Carried
	if carried == nil {
		carried = Validators(signers)
	}

	extra := &types.ExtraData{
		Vanity:     make([]byte, types.ExtraVanityLength),
		Validators: carried,
	}
	encoded, err := extra.Encode()
	if err != nil {
		t.Fatalf("encode extraData: %v", err)
	}

	h := &ethtypes.Header{
		Number:     new(big.Int).SetUint64(opts.Height),
		Difficulty: big.NewInt(1),
		Time:       opts.Time,
		Root:       opts.StateRoot,
		Extra:      encoded,
	}

	// The commit-seal digest strips the seals, so it is stable across adding them.
	digest, err := types.CommitSealHash(h)
	if err != nil {
		t.Fatalf("commit seal hash: %v", err)
	}
	for _, k := range signers[:seals] {
		sig, err := crypto.Sign(digest.Bytes(), k)
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		extra.Seals = append(extra.Seals, sig)
	}

	if h.Extra, err = extra.Encode(); err != nil {
		t.Fatalf("re-encode extraData: %v", err)
	}
	return h
}

// RLP encodes a header the way a Header client message carries it.
func RLP(t *testing.T, h *ethtypes.Header) []byte {
	t.Helper()
	bz, err := rlp.EncodeToBytes(h)
	if err != nil {
		t.Fatalf("encode header: %v", err)
	}
	return bz
}

// proofList collects trie nodes in the shape eth_getProof returns them.
type proofList [][]byte

func (p *proofList) Put(_, value []byte) error {
	*p = append(*p, common.CopyBytes(value))
	return nil
}

func (p *proofList) Delete(_ []byte) error { panic("proofList: Delete not supported") }

// State is a synthetic two-level state: one contract account whose storage holds
// the given slots, with the proofs needed to verify any of them.
type State struct {
	// Root is the state root to put in a header.
	Root common.Hash
	// Contract is the account holding the storage.
	Contract common.Address
	// AccountProof proves Contract against Root.
	AccountProof [][]byte

	storage *trie.Trie
}

// NewState builds a state trie containing one contract with the given storage.
func NewState(t *testing.T, contract common.Address, slots map[common.Hash][]byte) State {
	t.Helper()

	storage := newTrie(t)
	for slot, value := range slots {
		// Mirror how a chain writes storage: trimmed, then RLP-encoded into the
		// leaf (geth core/state/state_object.go).
		encoded, err := rlp.EncodeToBytes(common.TrimLeftZeroes(value))
		if err != nil {
			t.Fatalf("encode storage value: %v", err)
		}
		update(t, storage, crypto.Keccak256(slot.Bytes()), encoded)
	}

	acc := ethtypes.NewEmptyStateAccount()
	acc.Root = storage.Hash()
	accBlob, err := rlp.EncodeToBytes(acc)
	if err != nil {
		t.Fatalf("encode account: %v", err)
	}

	state := newTrie(t)
	update(t, state, crypto.Keccak256(contract.Bytes()), accBlob)

	return State{
		Root:         state.Hash(),
		Contract:     contract,
		AccountProof: prove(t, state, crypto.Keccak256(contract.Bytes())),
		storage:      storage,
	}
}

// StorageProof returns the proof for one slot, present or absent.
func (s State) StorageProof(t *testing.T, slot common.Hash) [][]byte {
	t.Helper()
	return prove(t, s.storage, crypto.Keccak256(slot.Bytes()))
}

func newTrie(t *testing.T) *trie.Trie {
	t.Helper()
	return trie.NewEmpty(triedb.NewDatabase(rawdb.NewMemoryDatabase(), nil))
}

func update(t *testing.T, tr *trie.Trie, key, value []byte) {
	t.Helper()
	if err := tr.Update(key, value); err != nil {
		t.Fatalf("trie update: %v", err)
	}
}

func prove(t *testing.T, tr *trie.Trie, key []byte) [][]byte {
	t.Helper()
	var pl proofList
	if err := tr.Prove(key, &pl); err != nil {
		t.Fatalf("trie prove: %v", err)
	}
	return pl
}
