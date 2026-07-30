package types

import (
	"errors"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
)

var (
	// ErrNotMonotonic is returned when a header does not advance past the trusted
	// height.
	ErrNotMonotonic = errors.New("qbft: header does not advance the client")
	// ErrTimeRegression is returned when a header's timestamp is not after the
	// trusted one.
	ErrTimeRegression = errors.New("qbft: header timestamp moves backwards")
	// ErrTrustingPeriodExpired is returned when too much counterparty time has
	// passed since the trusted state for it to still vouch for a new header.
	ErrTrustingPeriodExpired = errors.New("qbft: trusting period expired")
	// ErrFromTheFuture is returned when a header's timestamp is further ahead of
	// local time than the configured clock drift allows.
	ErrFromTheFuture = errors.New("qbft: header timestamp beyond max clock drift")
	// ErrNotSameHeight is returned when a misbehaviour submission carries headers
	// at different heights, which is not evidence of anything.
	ErrNotSameHeight = errors.New("qbft: misbehaviour headers are at different heights")
	// ErrSameBlock is returned when a misbehaviour submission carries the same
	// block twice.
	ErrSameBlock = errors.New("qbft: misbehaviour headers are the same block")
)

// TrustedState is what the client already believes: the height it has verified,
// that block's time, and the validator set entitled to seal the next one.
//
// This is the plain-Go shape of a stored consensus state. Keeping it free of
// proto and ibc-go types is what lets the verification logic outlive an ibc-go
// interface change.
type TrustedState struct {
	Height     uint64
	Timestamp  time.Time
	Validators []common.Address
}

// VerifyHeader checks that h can be accepted on top of trusted.
//
// Order matters: the cheap structural checks run before signature recovery, so a
// malformed or stale submission cannot make the client do elliptic-curve work.
func VerifyHeader(
	trusted TrustedState,
	h *ethtypes.Header,
	now time.Time,
	trustingPeriod, maxClockDrift time.Duration,
) error {
	if h.Number == nil {
		return ErrNoNumber
	}

	height := h.Number.Uint64()
	if height <= trusted.Height {
		return fmt.Errorf("%w: header %d is not above trusted %d", ErrNotMonotonic, height, trusted.Height)
	}

	// Besu header timestamps are seconds since the epoch.
	headerTime := time.Unix(int64(h.Time), 0).UTC()
	if !headerTime.After(trusted.Timestamp) {
		return fmt.Errorf("%w: header %s is not after trusted %s",
			ErrTimeRegression, headerTime, trusted.Timestamp)
	}
	if headerTime.Sub(trusted.Timestamp) >= trustingPeriod {
		return fmt.Errorf("%w: %s elapsed since the trusted state, limit %s",
			ErrTrustingPeriodExpired, headerTime.Sub(trusted.Timestamp), trustingPeriod)
	}
	if headerTime.After(now.Add(maxClockDrift)) {
		return fmt.Errorf("%w: header %s is beyond %s from %s",
			ErrFromTheFuture, headerTime, maxClockDrift, now)
	}

	return VerifyCommitSeals(h, trusted.Validators)
}

// NextTrustedState returns the state to store once h has been verified: its
// height and time, and the validator set h itself carries.
//
// The set advances only here, after verification against the previous set, which
// is the whole of the chain-following rule.
func NextTrustedState(h *ethtypes.Header) (TrustedState, error) {
	if h.Number == nil {
		return TrustedState{}, ErrNoNumber
	}
	validators, err := HeaderValidators(h)
	if err != nil {
		return TrustedState{}, err
	}
	return TrustedState{
		Height:     h.Number.Uint64(),
		Timestamp:  time.Unix(int64(h.Time), 0).UTC(),
		Validators: validators,
	}, nil
}

// DetectMisbehaviour reports whether h1 and h2 are evidence that the
// counterparty's validators equivocated: the same height, both carrying a valid
// quorum of seals from the trusted set, but different block hashes.
//
// QBFT is instantly final, so two such blocks cannot both be legitimate — a
// quorum signed conflicting history. Returning an error rather than false for a
// malformed submission is deliberate: "these headers prove nothing" and "this
// submission is nonsense" are different answers, and a caller that conflates
// them would silently accept garbage as exoneration.
func DetectMisbehaviour(trusted TrustedState, h1, h2 *ethtypes.Header) (bool, error) {
	if h1.Number == nil || h2.Number == nil {
		return false, ErrNoNumber
	}
	if h1.Number.Cmp(h2.Number) != 0 {
		return false, fmt.Errorf("%w: %d and %d", ErrNotSameHeight, h1.Number, h2.Number)
	}

	hash1, err := BlockHash(h1)
	if err != nil {
		return false, err
	}
	hash2, err := BlockHash(h2)
	if err != nil {
		return false, err
	}
	if hash1 == hash2 {
		return false, fmt.Errorf("%w: %s", ErrSameBlock, hash1)
	}

	// Both must be genuinely sealed by the trusted set. One valid header beside a
	// forgery is not misbehaviour, and freezing on it would let anyone disable the
	// corridor with a fabricated second header.
	if err := VerifyCommitSeals(h1, trusted.Validators); err != nil {
		return false, fmt.Errorf("qbft: first misbehaviour header: %w", err)
	}
	if err := VerifyCommitSeals(h2, trusted.Validators); err != nil {
		return false, fmt.Errorf("qbft: second misbehaviour header: %w", err)
	}

	return true, nil
}
