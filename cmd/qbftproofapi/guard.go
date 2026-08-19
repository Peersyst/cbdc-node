package main

// The two safety checks that stand between a stateless attestor and the two
// irreversible outcomes it can be talked into.
//
// # WHY THESE LIVE HERE
//
// cosmos/ibc-attestor (DEC-32) keeps no record of what it has signed and cannot
// tell one instance of a chain from another. cmd/qbftattestor carried both
// guards internally; adopting upstream drops them. They ran briefly as a
// separate proxy, which was a hop in the money path earning its keep only
// because it could not be bypassed by configuration. This process is the sole
// caller of the attestor, so that property costs nothing to keep here and one
// fewer process to run.
//
//	⚠️ If a second caller ever reaches the attestor -- upstream's cosmos-to-eth
//	aggregator at m-of-n is the realistic case -- these checks no longer cover
//	it, and they must move back in front of the attestor rather than beside it.
//
// # THE TWO OUTCOMES
//
//  1. FREEZE. AttestationLightClient records every height's timestamp forever
//     and sets isFrozen on seeing a second, different one, with no unfreeze.
//     guardHeight makes that input impossible to request.
//
//  2. WRONGFUL REFUND. A receipt-absence attestation is authority to release
//     escrow. provenAbsent re-establishes absence from the store directly
//     rather than trusting an app-level boolean.
//
// Order is the whole design for (1): the record is fsync'd BEFORE the attestor
// is asked. A signature is a bearer instrument -- once a conflicting one exists,
// anyone who ever sees it can freeze the client with it -- so the only useful
// guard is one that prevents it being produced, not one that notices afterwards.

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sync"

	rpcclient "github.com/cometbft/cometbft/rpc/client"
)

const (
	seenFile    = "seen.jsonl"
	genesisFile = "genesis.json"
)

type seenRecord struct {
	Height    uint64 `json:"height"`
	Timestamp uint64 `json:"timestamp"`
}

// genesisMarker pins the guard state to one chain INSTANCE. Block 1's hash
// changes on every re-genesis even when the chain id is reused, which is exactly
// the case a chain-id comparison cannot catch.
type genesisMarker struct {
	ChainID    string `json:"cbdc_chain_id"`
	Block1Hash string `json:"block1_hash"`
}

type guardState struct {
	mu      sync.Mutex
	seen    map[uint64]uint64
	seenLog *os.File
}

// guardHeight durably records (height, ts) and returns nil only when asking for
// an attestation of that pair cannot contradict anything already released.
func (s *server) guardHeight(height, ts uint64) error {
	g := s.guard
	g.mu.Lock()
	defer g.mu.Unlock()

	if prev, ok := g.seen[height]; ok {
		if prev != ts {
			return fmt.Errorf(
				"REFUSING: height %d was already attested as %d, this node now reads %d -- "+
					"releasing both would freeze the light client permanently, with no unfreeze",
				height, prev, ts)
		}
		return nil // same pair; re-requesting it is idempotent
	}

	b, err := json.Marshal(seenRecord{Height: height, Timestamp: ts})
	if err != nil {
		return err
	}
	if _, err := g.seenLog.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("guard not durable, refusing to proceed: %w", err)
	}
	// The Sync is the point: no attestation may be REQUESTED whose record a
	// crash could forget.
	if err := g.seenLog.Sync(); err != nil {
		return fmt.Errorf("guard not durable, refusing to proceed: %w", err)
	}
	g.seen[height] = ts
	return nil
}

// cometHeight converts a proto/ABI uint64 height into the int64 CometBFT's RPC
// takes, refusing rather than wrapping.
//
// 🔴 A wrapped value is not a rounding error here. A NEGATIVE height means
// "latest" to the CometBFT RPC, so an overflowed height would silently anchor a
// guard record or an absence proof to a FLOATING height instead of the fixed one
// the caller asked about. Both outcomes are irreversible -- one can freeze the
// light client, the other releases escrow -- so this refuses instead.
func cometHeight(height uint64) (int64, error) {
	if height > math.MaxInt64 {
		return 0, fmt.Errorf("height %d exceeds the int64 range CometBFT accepts", height)
	}
	return int64(height), nil
}

// uint64Height converts a CometBFT int64 height into the uint64 the proto and
// ABI sides carry. The mirror of cometHeight, refused for the mirror reason: a
// negative height widened into uint64 becomes an enormous number, and this one
// is on its way into the guard log and an attestation.
func uint64Height(h int64) (uint64, error) {
	if h < 0 {
		return 0, fmt.Errorf("node reported a negative height (%d), which cannot be attested", h)
	}
	return uint64(h), nil
}

// blockTimeSeconds reads a block's timestamp in unix seconds.
func (s *server) blockTimeSeconds(ctx context.Context, height uint64) (uint64, error) {
	h, err := cometHeight(height)
	if err != nil {
		return 0, err
	}
	blk, err := s.cbdc.Block(ctx, &h)
	if err != nil {
		return 0, err
	}
	if blk.Block == nil {
		return 0, fmt.Errorf("no block at height %d", height)
	}
	// A pre-epoch block time would wrap into an enormous uint64 and be recorded
	// as this height's timestamp forever. No real chain produces one; a node
	// that does is malfunctioning, and this guard's whole job is to not write
	// what it cannot stand behind.
	sec := blk.Block.Header.Time.Unix()
	if sec < 0 {
		return 0, fmt.Errorf("block %d reports a pre-1970 timestamp (%d), refusing to attest it", height, sec)
	}
	return uint64(sec), nil
}

// provenAbsent returns nil only when cbdc-node has POSITIVELY shown that no
// value exists at path as of height. This backs the signature that releases the
// counterparty's escrow, so every ambiguous outcome lands on the error side.
//
// 🔴 The trap: the SDK's IAVL store answers a query for a PRUNED OR NONEXISTENT
// version with code 0 and an empty value -- byte-for-byte identical to genuine
// absence. Deriving absence from an app-level `received=false` therefore turns a
// question the node could not answer into a refund. (cosmos/ibc-attestor does
// exactly that; its own audit fix, branch fix/audit-m2-cosmos-receipt-app-code,
// is unmerged as of 2026-08-14 and only adds a code check -- it still demands
// neither a proof nor a matching height. So this check stays even after that
// lands.)
//
// The countermeasure is Prove. With proving requested the store must build an
// absence proof at exactly that version, and rootmulti turns "version not
// available" into a hard error instead of an empty success. The acceptance test
// is therefore four-part: code 0, AND the response echoes the height asked
// about, AND proof ops are present, AND the value is empty. The IAVL proof
// itself is not verified -- this node is our trust anchor either way, the same
// one every membership attestation reads -- what Prove buys is disambiguation.
func (s *server) provenAbsent(ctx context.Context, path []byte, height uint64) error {
	// Height 0 means "latest" to the RPC and proving is rejected below height 2;
	// a floating height must never anchor an absence claim.
	if height < 2 {
		return fmt.Errorf("refusing at height %d: absence is only meaningful at a fixed height above 1", height)
	}

	h, err := cometHeight(height)
	if err != nil {
		return err
	}
	res, err := s.cbdc.ABCIQueryWithOptions(ctx, "store/ibc/key", path,
		rpcclient.ABCIQueryOptions{Height: h, Prove: true})
	if err != nil {
		return fmt.Errorf("node could not answer, which proves nothing: %w", err)
	}
	resp := res.Response
	if resp.Code != 0 {
		return fmt.Errorf("abci query failed (code %d): %s -- a failed query is not absence", resp.Code, resp.Log)
	}
	// Compared as int64 against the checked height, so neither side is converted.
	if resp.Height != h {
		return fmt.Errorf("node answered for height %d, not the requested %d -- refusing to attest absence at a height it did not evaluate", resp.Height, height)
	}
	if resp.ProofOps == nil || len(resp.ProofOps.Ops) == 0 {
		return fmt.Errorf("no proof ops at height %d -- an unproven empty answer is indistinguishable from a pruned or missing version", height)
	}
	if len(resp.Value) != 0 {
		return fmt.Errorf("a value EXISTS at that path (0x%s) and height %d -- the packet WAS received; "+
			"attesting its absence would release escrow that must not be released", hex.EncodeToString(path), height)
	}
	return nil
}

// openGuardState loads the durable log and reopens it for appending.
//
// A trailing record with no newline is a crash mid-append: its attestation was
// never requested (guardHeight persists before asking), so it is truncated
// away -- truncated, not just skipped, or the next append would fuse with it
// into a corrupt record that hides every height recorded after it. Anything
// else that fails to parse means the log was edited or shared between
// processes, and attesting on top of an untrusted log is the freeze risk
// itself, so it is fatal. So is a log already holding two timestamps for one
// height: the conflicting signature may already exist.
func openGuardState(dir string) (*guardState, error) {
	g := &guardState{seen: map[uint64]uint64{}}
	path := filepath.Join(dir, seenFile)

	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	rest, goodLen := raw, 0
	for len(rest) > 0 {
		nl := bytes.IndexByte(rest, '\n')
		if nl < 0 {
			log.Printf("guard: truncating torn trailing record %q from %s (crash mid-append; its attestation was never requested)", rest, path)
			if err := os.Truncate(path, int64(goodLen)); err != nil {
				return nil, fmt.Errorf("truncate torn record: %w", err)
			}
			break
		}
		line := rest[:nl]
		rest = rest[nl+1:]
		goodLen += nl + 1
		var rec seenRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("corrupt record in %s: %q: %v", path, line, err)
		}
		if prev, ok := g.seen[rec.Height]; ok && prev != rec.Timestamp {
			return nil, fmt.Errorf(
				"%s records two timestamps for height %d (%d then %d): the freeze guard has already been violated once; do NOT attest against the existing light client",
				path, rec.Height, prev, rec.Timestamp)
		}
		g.seen[rec.Height] = rec.Timestamp
	}

	g.seenLog, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	return g, nil
}

// checkGenesis records the chain instance on first run and refuses to start
// against a different one thereafter. This is the re-genesis detector: after a
// re-genesis the light client must be redeployed before anything is attested,
// and refusing to start is how that gets noticed before a freeze rather than
// after one.
func checkGenesis(dir, chainID, block1 string) error {
	path := filepath.Join(dir, genesisFile)
	want := genesisMarker{ChainID: chainID, Block1Hash: block1}

	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		out, _ := json.Marshal(want)
		return os.WriteFile(path, out, 0o600)
	} else if err != nil {
		return err
	}
	var have genesisMarker
	if err := json.Unmarshal(b, &have); err != nil {
		return fmt.Errorf("%s is unreadable: %w", path, err)
	}
	if have.ChainID != want.ChainID || have.Block1Hash != want.Block1Hash {
		return fmt.Errorf(
			"this guard state belongs to chain %s block1=%s, but the node is %s block1=%s"+
				" -- a re-genesis restarts heights the light client already holds timestamps"+
				" for, so attesting against it freezes the client permanently; redeploy the"+
				" AttestationLightClient and migrateClient it behind the existing client id,"+
				" THEN delete %s",
			have.ChainID, have.Block1Hash, want.ChainID, want.Block1Hash, dir)
	}
	return nil
}

// block1Hash identifies the chain instance.
func (s *server) block1Hash(ctx context.Context) (string, error) {
	one := int64(1)
	blk, err := s.cbdc.Block(ctx, &one)
	if err != nil {
		return "", err
	}
	return blk.BlockID.Hash.String(), nil
}
