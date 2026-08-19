package types

import (
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
)

var (
	// ErrUnknownCommitter is returned when a committed seal recovers to an address
	// outside the trusted validator set.
	ErrUnknownCommitter = errors.New("qbft: committed seal from outside the validator set")
	// ErrDuplicateSeal is returned when one validator seals the same header twice.
	ErrDuplicateSeal = errors.New("qbft: duplicate committed seal")
	// ErrQuorumNotMet is returned when a header carries fewer distinct seals than
	// QBFT finality requires.
	ErrQuorumNotMet = errors.New("qbft: committed seals below quorum")
	// ErrTooManySeals is returned when a header carries more committed seals than
	// the trusted validator set has members. Such a header is invalid by
	// construction -- it must repeat a sealer or include a non-member -- so it is
	// rejected before any signature recovery.
	ErrTooManySeals = errors.New("qbft: more committed seals than validators")
)

// RequiredQuorum returns the number of distinct committed seals a QBFT header must
// carry to be final: ceil(2n/3) of the validator set.
//
// Besu: BftHelpers.calculateRequiredValidatorQuorum — Util.fastDivCeiling(2 * validatorCount, 3).
// The ceiling is expressed as (2n+2)/3 in integer arithmetic.
func RequiredQuorum(validatorCount int) int {
	if validatorCount <= 0 {
		return 0
	}
	return (2*validatorCount + 2) / 3
}

// VerifyCommitSeals checks that h carries a quorum of committed seals from distinct
// members of validators.
//
// validators is the set trusted *for this height*. Under the chain-following model
// that is the set carried by the last verified header, never the set carried by h —
// a header cannot authorize the validator set that vouches for it.
func VerifyCommitSeals(h *ethtypes.Header, validators []common.Address) error {
	if len(validators) == 0 {
		return ErrNoValidators
	}

	// A valid header carries at most one seal per trusted validator: every
	// committer must be a distinct member of the set that sealed it. Rejecting on
	// the seal count before recovery bounds the signature-recovery work an
	// attacker-supplied header can force to len(validators), and rejects nothing
	// the membership and duplicate checks below would have accepted.
	e, err := DecodeExtraData(h.Extra)
	if err != nil {
		return err
	}
	if len(e.Seals) > len(validators) {
		return fmt.Errorf("%w: %d seals, %d validators", ErrTooManySeals, len(e.Seals), len(validators))
	}

	committers, err := RecoverCommitters(h)
	if err != nil {
		return err
	}

	trusted := make(map[common.Address]struct{}, len(validators))
	for _, v := range validators {
		trusted[v] = struct{}{}
	}

	seen := make(map[common.Address]struct{}, len(committers))
	for _, c := range committers {
		if _, ok := trusted[c]; !ok {
			return fmt.Errorf("%w: %s", ErrUnknownCommitter, c)
		}
		if _, ok := seen[c]; ok {
			return fmt.Errorf("%w: %s", ErrDuplicateSeal, c)
		}
		seen[c] = struct{}{}
	}

	if quorum := RequiredQuorum(len(validators)); len(seen) < quorum {
		return fmt.Errorf("%w: %d of %d, need %d", ErrQuorumNotMet, len(seen), len(validators), quorum)
	}
	return nil
}

// HeaderValidators returns the validator set the header itself carries. Once h has
// been verified against the previously trusted set, this becomes the set trusted for
// the next height — which is how the client follows QBFT set changes without a
// client migration.
func HeaderValidators(h *ethtypes.Header) ([]common.Address, error) {
	e, err := DecodeExtraData(h.Extra)
	if err != nil {
		return nil, err
	}
	if len(e.Validators) == 0 {
		return nil, ErrNoValidators
	}
	return e.Validators, nil
}
