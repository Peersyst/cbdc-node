package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func newTestServer(t *testing.T, dir string, capacity int) *server {
	t.Helper()
	s := &server{seen: map[uint64]uint64{}, seenCap: capacity}
	require.NoError(t, s.openState(dir))
	t.Cleanup(func() { s.seenLog.Close() })
	return s
}

// The defect being fixed: the guard used to live only in memory, so a restart
// forgot every attested height. A fresh server over the same state dir must
// still refuse the conflicting timestamp.
func TestGuard_SurvivesRestart(t *testing.T) {
	dir := t.TempDir()

	s := newTestServer(t, dir, seenLimit)
	require.NoError(t, s.guard(7, 100))
	require.NoError(t, s.seenLog.Close())

	s2 := newTestServer(t, dir, seenLimit)
	err := s2.guard(7, 200)
	require.ErrorContains(t, err, "freeze")
	require.NoError(t, s2.guard(7, 100), "re-attesting the SAME pair is idempotent")
}

// If the record cannot reach disk, no signature may be produced: a signed
// attestation the log would forget is exactly the restart hole reopened.
func TestGuard_RefusesWhenNotDurable(t *testing.T) {
	dir := t.TempDir()
	s := newTestServer(t, dir, seenLimit)
	require.NoError(t, s.seenLog.Close()) // make the append fail

	err := s.guard(1, 100)
	require.ErrorIs(t, err, errNotDurable)
	require.NotContains(t, s.seen, uint64(1),
		"a record that did not reach disk must not be trusted in memory either")
}

// Eviction must refuse, not forget: an evicted height is refused with EITHER
// timestamp, because signing it unchecked is how eviction used to silently
// lose the freeze guarantee.
func TestGuard_EvictionRefusesInsteadOfForgetting(t *testing.T) {
	dir := t.TempDir()
	s := newTestServer(t, dir, 4)
	for h := uint64(1); h <= 5; h++ {
		require.NoError(t, s.guard(h, h*10))
	}
	require.Equal(t, uint64(1), s.lowWater)

	require.Error(t, s.guard(1, 999), "conflicting timestamp for an evicted height")
	require.Error(t, s.guard(1, 10), "even the original timestamp: absence from the map proves nothing here")
	require.NoError(t, s.guard(5, 50), "heights above the low-water mark are unaffected")
}

// A trailing record with no newline is a crash mid-append; its signature was
// never produced, so it is dropped -- and truncated from disk, or the next
// append would fuse with it into a corrupt record.
func TestOpenState_TruncatesTornTrailingRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, seenFile)
	require.NoError(t, os.WriteFile(path,
		[]byte(`{"height":1,"timestamp":10}`+"\n"+`{"height":2,"tim`), 0o600))

	s := newTestServer(t, dir, seenLimit)
	require.Equal(t, map[uint64]uint64{1: 10}, s.seen)

	require.NoError(t, s.guard(2, 20))
	require.NoError(t, s.seenLog.Close())
	s2 := newTestServer(t, dir, seenLimit)
	require.Equal(t, map[uint64]uint64{1: 10, 2: 20}, s2.seen)
}

// Two timestamps for one height in the log means the guard has already been
// violated; starting up and signing on top of that would be the freeze risk
// itself.
func TestOpenState_RefusesConflictingLog(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, seenFile),
		[]byte(`{"height":1,"timestamp":10}`+"\n"+`{"height":1,"timestamp":11}`+"\n"), 0o600))

	s := &server{seen: map[uint64]uint64{}, seenCap: seenLimit}
	require.ErrorContains(t, s.openState(dir), "two timestamps")
}

func TestCheckGenesis(t *testing.T) {
	dir := t.TempDir()

	require.NoError(t, checkGenesis(dir, "cbdc-1", "AAAA"), "first run adopts the chain instance")
	require.NoError(t, checkGenesis(dir, "cbdc-1", "AAAA"), "same instance restarts fine")

	// Same chain id, different block 1 hash: the exact hole the /status
	// chain-id check cannot see.
	require.ErrorContains(t, checkGenesis(dir, "cbdc-1", "BBBB"), "RE-GENESISED")

	require.Error(t, checkGenesis(dir, "cbdc-2", "AAAA"), "a state dir must not be shared across chains")

	// -reset-state is the escape hatch once the light client is redeployed.
	require.NoError(t, resetState(dir))
	require.NoError(t, checkGenesis(dir, "cbdc-1", "BBBB"))
}
