package main

// Durable state for the freeze guard. Everything here exists because a guard
// held only in memory is worthless in the one scenario that matters -- a
// restart: the light client freezes permanently on the SECOND signature, so
// the record of the first must outlive the process.
//
// Layout under -state-dir:
//
//	seen.jsonl   append-only log, one {"height","timestamp"} JSON line per
//	             attested height, fsync'd BEFORE any signature is produced
//	genesis.json the chain instance this state belongs to, recorded at first
//	             run and compared on every start (re-genesis detection)

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
)

const (
	seenFile    = "seen.jsonl"
	genesisFile = "genesis.json"
)

// errNotDurable marks guard refusals caused by the record not reaching disk,
// as opposed to a timestamp conflict. Callers report it as a server-side
// failure, but the response is the same: no signature.
var errNotDurable = errors.New("freeze guard not durable")

type seenRecord struct {
	Height    uint64 `json:"height"`
	Timestamp uint64 `json:"timestamp"`
}

// genesisMarker pins the state dir to one chain INSTANCE, not just one chain
// id. Block 1's hash changes on every re-genesis (genesis time and app hash
// feed it) even when the id is reused, which is exactly the case the /status
// chain-id check cannot catch.
type genesisMarker struct {
	ChainID    string `json:"cbdc_chain_id"`
	Block1Hash string `json:"block1_hash"`
}

// guard records (height, ts) durably and returns nil only when signing that
// pair cannot contradict anything this process has ever signed. It must
// succeed BEFORE signing, never after: a crash between signing and recording
// would reopen the exact hole this exists to close, while a durable record
// whose signature was never produced is harmless.
func (s *server) guard(height, ts uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.seen[height]; ok {
		if prev != ts {
			return fmt.Errorf(
				"REFUSING: already attested height %d as %d, now reading %d -- signing both would freeze the client permanently",
				height, prev, ts)
		}
		return nil // same pair already recorded; re-signing it is idempotent
	}
	// Absence from the map proves nothing at or below the low-water mark: the
	// entry may have been evicted, and the append-only log has no index to
	// consult. Refusing is the only answer that cannot freeze the client, and
	// heights this old are ones the corridor has long moved past.
	if height <= s.lowWater {
		return fmt.Errorf(
			"REFUSING: height %d is at or below the eviction low-water mark %d, so a previous attestation for it can no longer be checked",
			height, s.lowWater)
	}
	if err := s.appendSeenLocked(height, ts); err != nil {
		return fmt.Errorf("%w: %v", errNotDurable, err)
	}
	s.seen[height] = ts
	s.evictLocked()
	return nil
}

// appendSeenLocked writes one record and forces it to disk. The Sync is the
// point: a signature must never exist whose record a crash could forget.
// Caller must hold s.mu.
func (s *server) appendSeenLocked(height, ts uint64) error {
	b, err := json.Marshal(seenRecord{Height: height, Timestamp: ts})
	if err != nil {
		return err
	}
	if _, err := s.seenLog.Write(append(b, '\n')); err != nil {
		return err
	}
	return s.seenLog.Sync()
}

// openState loads the durable guard from dir and leaves s.seenLog open for
// appending.
//
// A trailing record with no newline is a crash mid-append: its signature was
// never produced (guard persists before signing), so it is truncated away --
// truncated, not just skipped, or the next append would fuse with it into a
// corrupt record. Anything else that fails to parse means the log was edited
// or shared between processes, and signing on top of an untrusted log is the
// freeze risk itself, so it is fatal.
func (s *server) openState(dir string) error {
	path := filepath.Join(dir, seenFile)
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	rest, goodLen := raw, 0
	for len(rest) > 0 {
		nl := bytes.IndexByte(rest, '\n')
		if nl < 0 {
			log.Printf("state: truncating torn trailing record %q from %s (crash mid-append; it was never signed)", rest, path)
			if err := os.Truncate(path, int64(goodLen)); err != nil {
				return fmt.Errorf("truncate torn record: %w", err)
			}
			break
		}
		line := rest[:nl]
		rest = rest[nl+1:]
		goodLen += nl + 1
		var rec seenRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return fmt.Errorf("corrupt record in %s: %q: %v", path, line, err)
		}
		if prev, ok := s.seen[rec.Height]; ok && prev != rec.Timestamp {
			return fmt.Errorf(
				"%s records two timestamps for height %d (%d then %d): the freeze guard has already been violated once; do NOT sign against the existing light client",
				path, rec.Height, prev, rec.Timestamp)
		}
		s.seen[rec.Height] = rec.Timestamp
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	s.seenLog = f
	if len(s.seen) > 0 {
		s.mu.Lock()
		s.evictLocked()
		s.mu.Unlock()
		log.Printf("state: loaded %d attested height(s) from %s", len(s.seen), path)
	}
	return nil
}

// evictLocked bounds `seen` once it exceeds s.seenCap, raising lowWater past
// the dropped heights. Caller must hold s.mu.
//
// Eviction no longer un-guards a height: guard REFUSES anything at or below
// lowWater instead of signing it unchecked. The durable log keeps every record
// regardless -- it is only the in-memory index that is dropped. An extra 10%
// is dropped each time so the sort amortizes across thousands of attestations
// instead of running on every one once the cap is reached.
func (s *server) evictLocked() {
	if len(s.seen) <= s.seenCap {
		return
	}
	heights := make([]uint64, 0, len(s.seen))
	for h := range s.seen {
		heights = append(heights, h)
	}
	sort.Slice(heights, func(i, j int) bool { return heights[i] < heights[j] })
	drop := len(s.seen) - s.seenCap + s.seenCap/10
	for _, h := range heights[:drop] {
		delete(s.seen, h)
	}
	s.lowWater = heights[drop-1]
	log.Printf("seen map trimmed to %d entries; heights at or below %d are now REFUSED rather than signed unguarded", len(s.seen), s.lowWater)
}

// checkGenesis refuses to run against a different chain INSTANCE than the one
// this state dir was created for. The /status chain-id check in main cannot
// see a re-genesis that reuses the id -- local-node.sh's `rm -rf $HOMEDIR`
// does exactly that, and it restarts heights from 1 with new timestamps while
// the deployed light client still holds the old ones.
func checkGenesis(dir, chainID, block1Hash string) error {
	path := filepath.Join(dir, genesisFile)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// First run: adopt this chain instance. Durable before anything is
		// signed, for the same reason the seen log is.
		b, err := json.Marshal(genesisMarker{ChainID: chainID, Block1Hash: block1Hash})
		if err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	}
	if err != nil {
		return err
	}
	var m genesisMarker
	if err := json.Unmarshal(bytes.TrimSpace(raw), &m); err != nil {
		return fmt.Errorf("corrupt %s: %v -- if the light client has been redeployed, -reset-state discards it", path, err)
	}
	if m.ChainID != chainID {
		return fmt.Errorf(
			"state dir %s belongs to chain %q, not %q -- one state dir per corridor; the signed payload carries no domain separation, so sharing one defeats the guard",
			dir, m.ChainID, chainID)
	}
	if m.Block1Hash != block1Hash {
		return fmt.Errorf(
			"chain %q has been RE-GENESISED: block 1 hash was %s when this attestor first ran, the node now reports %s. Heights are repeating with new timestamps; signing them with the same key would freeze the existing AttestationLightClient permanently and strand the escrow. If the light client has ALSO been redeployed, restart with -reset-state",
			chainID, m.Block1Hash, block1Hash)
	}
	return nil
}

// resetState discards the recorded chain identity and attested-height log.
// It is the only supported way out after a re-genesis, and it is safe ONLY
// when the light client has been redeployed too -- against the existing client
// it re-arms the exact freeze this state exists to prevent, hence the shouting
// where main invokes it.
func resetState(dir string) error {
	for _, name := range []string{seenFile, genesisFile} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
