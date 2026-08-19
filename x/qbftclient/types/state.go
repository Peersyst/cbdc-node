package types

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
)

var (
	// ErrInvalidClientState is returned when a client state is unusable as configured.
	ErrInvalidClientState = errors.New("qbft: invalid client state")
	// ErrInvalidConsensusState is returned when a consensus state is malformed.
	ErrInvalidConsensusState = errors.New("qbft: invalid consensus state")
)

// AddressLength is the byte length of an EVM address, restated here so the
// consensus-state checks do not depend on go-ethereum's constant naming.
const AddressLength = common.AddressLength

// maxUnixSeconds is the largest whole-second count that still has a nanosecond
// representation in int64 -- year 2262. It bounds both a duration in seconds and a
// unix timestamp in seconds.
const maxUnixSeconds int64 = math.MaxInt64 / int64(time.Second)

// maxDurationSeconds is that same bound unsigned, so the proto's uint64 fields can
// be compared against it without being converted first -- which is the conversion
// being made safe. The second-valued fields arrive from the counterparty, so they
// are rejected above this in Validate AND clamped at the conversion sites: the
// getters have no error return, and a wrapped trusting period reads as a NEGATIVE
// duration. Clamping is to zero, never to the maximum -- a client that trusts
// nothing is recoverable, one that trusts forever is not.
const maxDurationSeconds = uint64(maxUnixSeconds)

// timeFromSeconds converts a counterparty-supplied unix-seconds timestamp.
// go-ethereum types a header's Time as uint64 while time.Unix takes int64, so an
// out-of-range value WRAPS to a negative second count -- a pre-1970 date, which is
// older than any trusted state and so passes every freshness check downstream.
// Saturating to year 2262 instead makes those same checks reject it. One helper
// rather than a conversion per call site: the safe form has to be the easy one.
func timeFromSeconds(sec uint64) time.Time {
	if sec > maxDurationSeconds {
		return time.Unix(maxUnixSeconds, 0).UTC()
	}
	return time.Unix(int64(sec), 0).UTC()
}

// timeFromNanos is the same, for the nanosecond timestamps the ibc-go consensus
// state interface is defined in.
func timeFromNanos(nanos uint64) time.Time {
	if nanos > math.MaxInt64 {
		return time.Unix(0, math.MaxInt64).UTC()
	}
	return time.Unix(0, int64(nanos)).UTC()
}

// Validate reports whether the client state is usable. It is deliberately strict
// about the trusting period: a client created with a period longer than the
// counterparty's own guarantees will happily verify headers nobody stands behind.
func (cs *ClientState) Validate() error {
	if cs.ChainId == 0 {
		return fmt.Errorf("%w: chain id must be set", ErrInvalidClientState)
	}
	if cs.TrustingPeriod == 0 {
		return fmt.Errorf("%w: trusting period must be set", ErrInvalidClientState)
	}
	if cs.TrustingPeriod > maxDurationSeconds {
		return fmt.Errorf("%w: trusting period %d s overflows a duration",
			ErrInvalidClientState, cs.TrustingPeriod)
	}
	if cs.MaxClockDrift > maxDurationSeconds {
		return fmt.Errorf("%w: max clock drift %d s overflows a duration",
			ErrInvalidClientState, cs.MaxClockDrift)
	}
	if len(cs.IbcContractAddress) != AddressLength {
		return fmt.Errorf("%w: ibc contract address must be %d bytes, got %d",
			ErrInvalidClientState, AddressLength, len(cs.IbcContractAddress))
	}
	if cs.FrozenHeight != 0 && cs.FrozenHeight > cs.LatestHeight {
		return fmt.Errorf("%w: frozen height %d is above latest height %d",
			ErrInvalidClientState, cs.FrozenHeight, cs.LatestHeight)
	}
	return nil
}

// IsFrozen reports whether misbehavior has frozen this client.
func (cs *ClientState) IsFrozen() bool { return cs.FrozenHeight != 0 }

// ContractAddress returns the counterparty IBC contract whose storage holds packet
// commitments.
func (cs *ClientState) ContractAddress() common.Address {
	return common.BytesToAddress(cs.IbcContractAddress)
}

// TrustingPeriodDuration returns the trusting period as a duration. The proto keeps
// it in seconds because a duration message would pull in a well-known-type import
// for a value that is never sub-second.
func (cs *ClientState) TrustingPeriodDuration() time.Duration {
	if cs.TrustingPeriod > maxDurationSeconds {
		return 0
	}
	return time.Duration(cs.TrustingPeriod) * time.Second
}

// MaxClockDriftDuration returns the permitted clock drift as a duration.
func (cs *ClientState) MaxClockDriftDuration() time.Duration {
	if cs.MaxClockDrift > maxDurationSeconds {
		return 0
	}
	return time.Duration(cs.MaxClockDrift) * time.Second
}

// ValidateBasic reports whether the consensus state is well formed. The name comes
// from ibc-go's exported.ConsensusState interface, which this satisfies.
func (cs *ConsensusState) ValidateBasic() error {
	if cs.Timestamp == 0 {
		return fmt.Errorf("%w: timestamp must be set", ErrInvalidConsensusState)
	}
	if cs.Timestamp > math.MaxInt64 {
		return fmt.Errorf("%w: timestamp %d overflows int64 nanoseconds",
			ErrInvalidConsensusState, cs.Timestamp)
	}
	if len(cs.StateRoot) != common.HashLength {
		return fmt.Errorf("%w: state root must be %d bytes, got %d",
			ErrInvalidConsensusState, common.HashLength, len(cs.StateRoot))
	}
	if len(cs.Validators) == 0 {
		return fmt.Errorf("%w: %s", ErrInvalidConsensusState, ErrNoValidators)
	}
	for i, v := range cs.Validators {
		if len(v) != AddressLength {
			return fmt.Errorf("%w: validator %d must be %d bytes, got %d",
				ErrInvalidConsensusState, i, AddressLength, len(v))
		}
	}
	return nil
}

// Root returns the state root every membership proof at this height is verified
// against.
func (cs *ConsensusState) Root() common.Hash { return common.BytesToHash(cs.StateRoot) }

// ValidatorAddresses returns the stored set in the form the verification core uses.
func (cs *ConsensusState) ValidatorAddresses() []common.Address {
	out := make([]common.Address, len(cs.Validators))
	for i, v := range cs.Validators {
		out[i] = common.BytesToAddress(v)
	}
	return out
}

// Trusted converts a stored consensus state into the plain-Go shape the
// verification core takes. height is supplied by the caller because the consensus
// state is stored keyed by height rather than carrying it.
func (cs *ConsensusState) Trusted(height uint64) TrustedState {
	return TrustedState{
		Height:     height,
		Timestamp:  timeFromNanos(cs.Timestamp),
		Validators: cs.ValidatorAddresses(),
	}
}

// NewConsensusState builds the consensus state to store for a header that has
// already been verified.
//
// The timestamp is scaled from Besu's seconds to the nanoseconds the ibc-go
// consensus-state interface is defined in; the validator set is the one the header
// carries, which is what makes the set follow the chain.
func NewConsensusState(h *ethtypes.Header) (*ConsensusState, error) {
	validators, err := HeaderValidators(h)
	if err != nil {
		return nil, err
	}

	encoded := make([][]byte, len(validators))
	for i, v := range validators {
		encoded[i] = v.Bytes()
	}

	return &ConsensusState{
		// timeFromSeconds takes a uint64 and saturates, so the result is always at or
		// after the epoch and UnixNano is non-negative -- the conversion cannot wrap.
		//nolint:gosec // see above
		Timestamp:  uint64(timeFromSeconds(h.Time).UnixNano()),
		StateRoot:  h.Root.Bytes(),
		Validators: encoded,
	}, nil
}
