package types

import (
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// NewParams creates a new Params instance.
func NewParams(exchangeAddress string) Params {
	return Params{ExchangeAddress: exchangeAddress}
}

// DefaultParams returns a default set of parameters.
//
// The exchange address is deliberately empty, which leaves swapping disabled: it
// is an x/group policy address that does not exist until the group is created,
// so no genesis can name it. A chain comes up able to hold rates and unable to
// convert, rather than converting into whatever address a placeholder named.
func DefaultParams() Params {
	return NewParams("")
}

// Validate performs stateless validation of the parameter set.
func (p Params) Validate() error {
	// Empty is the default and means "swapping disabled" — a valid state, and
	// the one every chain starts in.
	if p.ExchangeAddress == "" {
		return nil
	}
	if _, err := sdk.AccAddressFromBech32(p.ExchangeAddress); err != nil {
		return errorsmod.Wrapf(ErrInvalidExchangeAddress, "%s: %s", p.ExchangeAddress, err)
	}
	return nil
}
