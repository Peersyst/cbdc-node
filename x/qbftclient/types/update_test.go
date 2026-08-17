package types_test

import (
	"crypto/ecdsa"
	"errors"
	"testing"
	"time"

	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

const (
	trustingPeriod = 14 * 24 * time.Hour // DEC-8
	maxClockDrift  = 10 * time.Second
)

func TestVerifyHeader_Accepts(t *testing.T) {
	keys := genKeys(t, 4)
	trusted := types.TrustedState{
		Height:     10,
		Timestamp:  time.Unix(1_000, 0).UTC(),
		Validators: validatorsOf(keys),
	}
	h := sealedHeaderAt(t, keys, 3, 11, 1_002)

	if err := types.VerifyHeader(trusted, h, time.Unix(1_002, 0).UTC(), trustingPeriod, maxClockDrift); err != nil {
		t.Errorf("header should verify, got %v", err)
	}
}

func TestVerifyHeader_HeightMustAdvance(t *testing.T) {
	keys := genKeys(t, 4)
	trusted := types.TrustedState{
		Height:     11,
		Timestamp:  time.Unix(1_000, 0).UTC(),
		Validators: validatorsOf(keys),
	}
	// Same height as trusted: a replay, not an update.
	h := sealedHeaderAt(t, keys, 3, 11, 1_002)

	err := types.VerifyHeader(trusted, h, time.Unix(1_002, 0).UTC(), trustingPeriod, maxClockDrift)
	if !errors.Is(err, types.ErrNotMonotonic) {
		t.Errorf("want ErrNotMonotonic, got %v", err)
	}
}

func TestVerifyHeader_TimeMustAdvance(t *testing.T) {
	keys := genKeys(t, 4)
	trusted := types.TrustedState{
		Height:     10,
		Timestamp:  time.Unix(2_000, 0).UTC(),
		Validators: validatorsOf(keys),
	}
	h := sealedHeaderAt(t, keys, 3, 11, 1_999)

	err := types.VerifyHeader(trusted, h, time.Unix(2_100, 0).UTC(), trustingPeriod, maxClockDrift)
	if !errors.Is(err, types.ErrTimeRegression) {
		t.Errorf("want ErrTimeRegression, got %v", err)
	}
}

// The trusting period is what a relayer heartbeat must beat; past it the trusted
// state can no longer vouch for anything.
func TestVerifyHeader_TrustingPeriodExpired(t *testing.T) {
	keys := genKeys(t, 4)
	start := uint64(1_000)
	trusted := types.TrustedState{
		Height:     10,
		Timestamp:  time.Unix(int64(start), 0).UTC(),
		Validators: validatorsOf(keys),
	}
	elapsed := uint64(trustingPeriod/time.Second) + 1
	h := sealedHeaderAt(t, keys, 3, 11, start+elapsed)

	//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
	err := types.VerifyHeader(trusted, h, time.Unix(int64(start+elapsed), 0).UTC(), trustingPeriod, maxClockDrift)
	if !errors.Is(err, types.ErrTrustingPeriodExpired) {
		t.Errorf("want ErrTrustingPeriodExpired, got %v", err)
	}
}

func TestVerifyHeader_BeyondClockDrift(t *testing.T) {
	keys := genKeys(t, 4)
	trusted := types.TrustedState{
		Height:     10,
		Timestamp:  time.Unix(1_000, 0).UTC(),
		Validators: validatorsOf(keys),
	}
	// Header claims a time well past local now + drift.
	h := sealedHeaderAt(t, keys, 3, 11, 1_100)

	err := types.VerifyHeader(trusted, h, time.Unix(1_010, 0).UTC(), trustingPeriod, maxClockDrift)
	if !errors.Is(err, types.ErrFromTheFuture) {
		t.Errorf("want ErrFromTheFuture, got %v", err)
	}
}

// A header sealed by a set the client does not trust must fail even when every
// structural check passes.
func TestVerifyHeader_UntrustedSigners(t *testing.T) {
	keys := genKeys(t, 4)
	strangers := genKeys(t, 4)
	trusted := types.TrustedState{
		Height:     10,
		Timestamp:  time.Unix(1_000, 0).UTC(),
		Validators: validatorsOf(strangers),
	}
	h := sealedHeaderAt(t, keys, 3, 11, 1_002)

	err := types.VerifyHeader(trusted, h, time.Unix(1_002, 0).UTC(), trustingPeriod, maxClockDrift)
	if !errors.Is(err, types.ErrUnknownCommitter) {
		t.Errorf("want ErrUnknownCommitter, got %v", err)
	}
}

// The set advances only after verification: NextTrustedState reads the set the
// verified header carries, which becomes the set trusted for the following height.
func TestNextTrustedState(t *testing.T) {
	keys := genKeys(t, 3)
	h := sealedHeaderAt(t, keys, 2, 42, 5_000)

	next, err := types.NextTrustedState(h)
	if err != nil {
		t.Fatalf("NextTrustedState: %v", err)
	}
	if next.Height != 42 {
		t.Errorf("height = %d, want 42", next.Height)
	}
	if !next.Timestamp.Equal(time.Unix(5_000, 0).UTC()) {
		t.Errorf("timestamp = %s, want %s", next.Timestamp, time.Unix(5_000, 0).UTC())
	}
	want := validatorsOf(keys)
	if len(next.Validators) != len(want) {
		t.Fatalf("got %d validators, want %d", len(next.Validators), len(want))
	}
	for i := range want {
		if next.Validators[i] != want[i] {
			t.Errorf("validator %d = %s, want %s", i, next.Validators[i], want[i])
		}
	}
}

// Rotation end to end, which is the whole of DEC-10's chain-following rule: a
// header sealed by the outgoing set may announce a different one, and that
// announced set — not the old one — verifies the next header.
func TestValidatorSetRotation(t *testing.T) {
	oldKeys := genKeys(t, 4)
	// Two validators leave, two join.
	newKeys := append(append([]*ecdsa.PrivateKey{}, oldKeys[:2]...), genKeys(t, 2)...)

	trusted := types.TrustedState{
		Height:     10,
		Timestamp:  time.Unix(1_000, 0).UTC(),
		Validators: validatorsOf(oldKeys),
	}

	// The rotation block: sealed by the OLD set, carrying the NEW one.
	rotation := sealedHeaderCarrying(t, oldKeys, validatorsOf(newKeys), 3, 11, 1_002)
	if err := types.VerifyHeader(trusted, rotation, time.Unix(1_002, 0).UTC(), trustingPeriod, maxClockDrift); err != nil {
		t.Fatalf("rotation header should verify against the old set: %v", err)
	}

	next, err := types.NextTrustedState(rotation)
	if err != nil {
		t.Fatalf("NextTrustedState: %v", err)
	}
	if len(next.Validators) != len(newKeys) || next.Validators[3] != validatorsOf(newKeys)[3] {
		t.Fatalf("trusted set did not advance to the carried set")
	}

	// The next header is sealed by the NEW set and must verify.
	follow := sealedHeaderAt(t, newKeys, 3, 12, 1_004)
	if err := types.VerifyHeader(next, follow, time.Unix(1_004, 0).UTC(), trustingPeriod, maxClockDrift); err != nil {
		t.Errorf("header sealed by the rotated-in set should verify: %v", err)
	}

	// The departed validators can no longer carry a header on their own: only two
	// of them remain in the new set, which is below its quorum of three.
	departed := sealedHeaderAt(t, oldKeys[2:], 2, 12, 1_004)
	if err := types.VerifyHeader(next, departed, time.Unix(1_004, 0).UTC(), trustingPeriod, maxClockDrift); err == nil {
		t.Error("a header sealed only by rotated-out validators must not verify")
	}
}

func TestDetectMisbehaviour(t *testing.T) {
	keys := genKeys(t, 4)
	trusted := types.TrustedState{Height: 10, Validators: validatorsOf(keys)}

	// Same height, both properly sealed, different block times -- so different
	// block hashes. QBFT is instantly final, so this is equivocation.
	h1 := sealedHeaderAt(t, keys, 3, 11, 1_002)
	h2 := sealedHeaderAt(t, keys, 3, 11, 1_003)

	got, err := types.DetectMisbehaviour(trusted, h1, h2)
	if err != nil {
		t.Fatalf("DetectMisbehaviour: %v", err)
	}
	if !got {
		t.Error("two validly-sealed conflicting headers should be misbehavior")
	}
}

func TestDetectMisbehaviour_DifferentHeights(t *testing.T) {
	keys := genKeys(t, 4)
	trusted := types.TrustedState{Height: 10, Validators: validatorsOf(keys)}

	_, err := types.DetectMisbehaviour(trusted,
		sealedHeaderAt(t, keys, 3, 11, 1_002),
		sealedHeaderAt(t, keys, 3, 12, 1_004))
	if !errors.Is(err, types.ErrNotSameHeight) {
		t.Errorf("want ErrNotSameHeight, got %v", err)
	}
}

func TestDetectMisbehaviour_SameBlock(t *testing.T) {
	keys := genKeys(t, 4)
	trusted := types.TrustedState{Height: 10, Validators: validatorsOf(keys)}
	h := sealedHeaderAt(t, keys, 3, 11, 1_002)

	_, err := types.DetectMisbehaviour(trusted, h, h)
	if !errors.Is(err, types.ErrSameBlock) {
		t.Errorf("want ErrSameBlock, got %v", err)
	}
}

// A forged second header must not freeze the client: otherwise anyone could
// disable the corridor by inventing a conflicting block.
func TestDetectMisbehaviour_ForgedSecondHeader(t *testing.T) {
	keys := genKeys(t, 4)
	forgers := genKeys(t, 4)
	trusted := types.TrustedState{Height: 10, Validators: validatorsOf(keys)}

	_, err := types.DetectMisbehaviour(trusted,
		sealedHeaderAt(t, keys, 3, 11, 1_002),
		sealedHeaderAt(t, forgers, 3, 11, 1_003))
	if !errors.Is(err, types.ErrUnknownCommitter) {
		t.Errorf("want the forged header rejected, got %v", err)
	}
}
