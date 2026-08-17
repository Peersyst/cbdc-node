package main

// Integration checks for the two guards, against a live cbdc-node. They skip
// when no node is reachable, so `go test ./...` stays green on a bare checkout.
//
// These are worth running against a real node rather than a mock: the failure
// they protect against -- an unanswerable query reading as genuine absence -- is
// a property of how the SDK's IAVL store answers, and a mock would simply
// reproduce whatever behavior was assumed when writing it.

import (
	"context"
	"os"
	"testing"
	"time"

	rpchttp "github.com/cometbft/cometbft/rpc/client/http"

	"github.com/peersyst/cbdc-node/x/qbftclient/attestor"
)

const testRPC = "http://127.0.0.1:26657"

func liveServer(t *testing.T) (*server, uint64) {
	t.Helper()
	cli, err := rpchttp.New(testRPC, "/websocket")
	if err != nil {
		t.Skipf("no cbdc-node at %s: %v", testRPC, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := cli.Status(ctx)
	if err != nil {
		t.Skipf("cbdc-node at %s not answering: %v", testRPC, err)
	}
	//nolint:gosec // a CometBFT height is positive; this is a test fixture
	return &server{cbdc: cli}, uint64(st.SyncInfo.LatestBlockHeight)
}

// A receipt that EXISTS must never be attested absent: that signature releases
// escrow for a packet that was delivered.
func TestProvenAbsent_RefusesWhenReceiptExists(t *testing.T) {
	s, tip := liveServer(t)
	path := attestor.ReceiptPath("qbftclient-0", 1) // seq 1 was received
	err := s.provenAbsent(context.Background(), path, tip-10)
	if err == nil {
		t.Fatal("provenAbsent accepted a receipt path that HAS a value -- this would refund a delivered packet")
	}
	t.Logf("correctly refused: %v", err)
}

// A sequence that was never received must be provable as absent, or the refund
// path is dead and escrow can never be released for a genuine timeout.
func TestProvenAbsent_AcceptsGenuineAbsence(t *testing.T) {
	s, tip := liveServer(t)
	path := attestor.ReceiptPath("qbftclient-0", 999999)
	if err := s.provenAbsent(context.Background(), path, tip-10); err != nil {
		t.Fatalf("provenAbsent rejected a genuinely absent receipt: %v", err)
	}
}

// An unproven or unanswerable height must not read as absence. Height 1 stands
// in for the whole class: proving is rejected there, and it is the boundary the
// code special-cases.
func TestProvenAbsent_RefusesUnprovableHeight(t *testing.T) {
	s, _ := liveServer(t)
	path := attestor.ReceiptPath("qbftclient-0", 999999)
	for _, h := range []uint64{0, 1} {
		if err := s.provenAbsent(context.Background(), path, h); err == nil {
			t.Fatalf("provenAbsent accepted height %d -- absence there proves nothing", h)
		}
	}
}

// The freeze guard must reject a second, DIFFERENT timestamp for one height,
// and must be idempotent for a repeat of the same pair.
func TestGuardHeight_RefusesConflictingTimestamp(t *testing.T) {
	dir := t.TempDir()
	g, err := openGuardState(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{guard: g}

	if err := s.guardHeight(100, 1700000000); err != nil {
		t.Fatalf("first attestation refused: %v", err)
	}
	if err := s.guardHeight(100, 1700000000); err != nil {
		t.Fatalf("repeat of the SAME pair must be idempotent, got: %v", err)
	}
	if err := s.guardHeight(100, 1700000001); err == nil {
		t.Fatal("guard allowed a second, different timestamp for height 100 -- that freezes the client permanently")
	}
}

// The record must survive a restart: the freeze happens on the SECOND
// signature, so a guard that forgets across restarts protects nothing in the
// one scenario it exists for.
func TestGuardHeight_SurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	g, err := openGuardState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&server{guard: g}).guardHeight(42, 1700000000); err != nil {
		t.Fatal(err)
	}
	g.seenLog.Close()

	reopened, err := openGuardState(dir) // simulate a restart
	if err != nil {
		t.Fatal(err)
	}
	if err := (&server{guard: reopened}).guardHeight(42, 1700000999); err == nil {
		t.Fatal("guard forgot height 42 across a restart -- the conflict it exists to stop would go through")
	}
}

// A re-genesis keeps the chain id and changes block 1's hash. Starting against
// it must be refused, because heights the light client already holds timestamps
// for are about to be re-produced with different ones.
func TestCheckGenesis_DetectsRegenesis(t *testing.T) {
	dir := t.TempDir()
	if err := checkGenesis(dir, "cbdc-honduras_5040000-1", "AAAA"); err != nil {
		t.Fatalf("first run should record, not refuse: %v", err)
	}
	if err := checkGenesis(dir, "cbdc-honduras_5040000-1", "AAAA"); err != nil {
		t.Fatalf("same instance should be accepted: %v", err)
	}
	if err := checkGenesis(dir, "cbdc-honduras_5040000-1", "BBBB"); err == nil {
		t.Fatal("same chain id with a different block 1 hash is a re-genesis and must be refused")
	}
	if _, err := os.Stat(dir + "/" + genesisFile); err != nil {
		t.Fatalf("genesis marker not written: %v", err)
	}
}
