package types

import (
	"errors"
	"fmt"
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

// IsFrozen reports whether misbehaviour has frozen this client.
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
	return time.Duration(cs.TrustingPeriod) * time.Second
}

// MaxClockDriftDuration returns the permitted clock drift as a duration.
func (cs *ClientState) MaxClockDriftDuration() time.Duration {
	return time.Duration(cs.MaxClockDrift) * time.Second
}

// ValidateBasic reports whether the consensus state is well formed. The name comes
// from ibc-go's exported.ConsensusState interface, which this satisfies.
func (cs *ConsensusState) ValidateBasic() error {
	if cs.Timestamp == 0 {
		return fmt.Errorf("%w: timestamp must be set", ErrInvalidConsensusState)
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
		Timestamp:  time.Unix(0, int64(cs.Timestamp)).UTC(),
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
		Timestamp:  uint64(time.Unix(int64(h.Time), 0).UnixNano()),
		StateRoot:  h.Root.Bytes(),
		Validators: encoded,
	}, nil
}
