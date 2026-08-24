package types

import (
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

func NewPrice(fromDenom, toDenom string, price math.LegacyDec) Price {
	return Price{
		FromDenom: fromDenom,
		ToDenom:   toDenom,
		Price:     price,
	}
}

// Validate performs stateless validation of an exchange rate. It is shared by
// MsgSetPrice.ValidateBasic and GenesisState.Validate so a rate can only enter
// the store through one set of rules.
func (p Price) Validate() error {
	if err := sdk.ValidateDenom(p.FromDenom); err != nil {
		return errorsmod.Wrapf(ErrInvalidDenom, "from denom %q: %s", p.FromDenom, err)
	}
	if err := sdk.ValidateDenom(p.ToDenom); err != nil {
		return errorsmod.Wrapf(ErrInvalidDenom, "to denom %q: %s", p.ToDenom, err)
	}
	if p.FromDenom == p.ToDenom {
		return errorsmod.Wrap(ErrSameDenom, p.FromDenom)
	}
	// A Dec that was never set decodes with a nil internal value, which would
	// make IsPositive panic rather than return false.
	if p.Price.IsNil() || !p.Price.IsPositive() {
		return errorsmod.Wrapf(ErrInvalidPrice, "%s -> %s", p.FromDenom, p.ToDenom)
	}
	return nil
}
