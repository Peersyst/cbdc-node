package besu_test

import (
	"context"
	"os"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/peersyst/cbdc-node/x/qbftclient/prover/besu"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// The live tests below run against a real Besu/QBFT node, which is the only thing
// that can prove our encodings match the chain's. Synthetic fixtures verify that we
// are self-consistent; nothing but a real node verifies that we agree with Besu.
//
// Bring one up with the cbweb3 genesis shape and run:
//
//	QBFT_BESU_RPC=http://127.0.0.1:8645 go test ./x/qbftclient/prover/besu/
//
// Without the variable they skip, so this stays runnable in CI without Besu.
func liveClient(t *testing.T) *besu.Client {
	t.Helper()

	url := os.Getenv("QBFT_BESU_RPC")
	if url == "" {
		t.Skip("QBFT_BESU_RPC not set; skipping live Besu checks")
	}

	c, err := besu.Dial(context.Background(), url)
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	t.Cleanup(c.Close)
	return c
}

// If our extraData codec, our RLP encoding or our round/seal handling diverged from
// Besu's by a single byte, the hash would differ and HeaderByNumber would refuse the
// header. Passing this against a real chain is what validates x/qbftclient/types.
func TestLive_HeaderEncodingMatchesTheChain(t *testing.T) {
	c := liveClient(t)
	ctx := context.Background()

	for _, height := range []uint64{1, 2, 3} {
		h, err := c.HeaderByNumber(ctx, height)
		if err != nil {
			t.Fatalf("height %d: %v", height, err)
		}
		if h.Number.Uint64() != height {
			t.Errorf("height %d: got %d", height, h.Number)
		}
	}
}

// A real header's committed seals must recover to the real validator set, and meet
// the quorum our RequiredQuorum computes. This exercises the commit-seal digest —
// the round-preserving, seal-stripping encoding — against genuine signatures.
func TestLive_CommitSealsVerify(t *testing.T) {
	c := liveClient(t)
	ctx := context.Background()

	// The set trusted for height N is the one carried by N-1, exactly as the light
	// client advances it.
	previous, err := c.HeaderByNumber(ctx, 1)
	if err != nil {
		t.Fatalf("height 1: %v", err)
	}
	trusted, err := types.HeaderValidators(previous)
	if err != nil {
		t.Fatalf("validators at height 1: %v", err)
	}

	header, err := c.HeaderByNumber(ctx, 2)
	if err != nil {
		t.Fatalf("height 2: %v", err)
	}

	if err := types.VerifyCommitSeals(header, trusted); err != nil {
		t.Fatalf("real committed seals must verify against the real validator set: %v", err)
	}

	committers, err := types.RecoverCommitters(header)
	if err != nil {
		t.Fatalf("RecoverCommitters: %v", err)
	}
	if len(committers) < types.RequiredQuorum(len(trusted)) {
		t.Errorf("recovered %d seals, quorum is %d of %d validators",
			len(committers), types.RequiredQuorum(len(trusted)), len(trusted))
	}
}

// eth_getProof output must satisfy our Merkle-Patricia verifier against the state
// root in the header we independently re-encoded. This closes the loop between the
// two halves — header verification and proof verification — on real data.
// ⚠️ Note the height: proofs are taken at a *recent* block on purpose.
//
// Besu prunes historical world state, so eth_getProof against an old height fails
// with "World state unavailable" — the header is still served, but the state behind
// it is gone. That is an operational constraint on the corridor, not a quirk of this
// test: a relayer that falls far enough behind cannot produce a proof at all, and
// the spoke's nodes must retain state for at least as long as the relayer may lag.
func TestLive_AccountProofVerifies(t *testing.T) {
	c := liveClient(t)
	ctx := context.Background()

	height := latestHeight(t, ctx) - 1
	header, err := c.HeaderByNumber(ctx, height)
	if err != nil {
		t.Fatalf("header: %v", err)
	}

	// A genesis-funded dev account: it exists, so its proof is a membership proof.
	account := common.HexToAddress("0xfe3b557e8fb62b89f4916b721be55ceb828dbd73")

	proof, err := c.ProofAt(ctx, account, []common.Hash{common.HexToHash("0x0")}, height)
	if err != nil {
		t.Fatalf("ProofAt: %v", err)
	}

	acc, err := types.VerifyAccount(header.Root, account, proof.AccountProof)
	if err != nil {
		t.Fatalf("a real account proof must verify against the state root we re-encoded: %v", err)
	}
	if acc.Balance == nil || acc.Balance.IsZero() {
		t.Error("the genesis-funded account should carry a balance")
	}

	// The account has no contract storage, so slot 0 must prove absent — the same
	// path a timeout takes before any packet has been received.
	if err := types.VerifyStorageAbsent(
		header.Root, account, common.HexToHash("0x0"),
		proof.AccountProof, proof.StorageProofs[0],
	); err != nil {
		t.Errorf("an unset slot on a real account must prove absent: %v", err)
	}
}

// latestHeight reads the chain head, so proofs can be taken at a height whose world
// state Besu still retains.
//
//nolint:revive // t *testing.T before ctx is the Go test-helper convention
func latestHeight(t *testing.T, ctx context.Context) uint64 {
	t.Helper()

	c, err := rpc.DialContext(ctx, os.Getenv("QBFT_BESU_RPC"))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	var head hexutil.Uint64
	if err := c.CallContext(ctx, &head, "eth_blockNumber"); err != nil {
		t.Fatalf("eth_blockNumber: %v", err)
	}
	return uint64(head)
}
