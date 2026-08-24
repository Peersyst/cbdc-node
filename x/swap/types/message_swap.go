package types

import (
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

var _ sdk.Msg = &MsgSwap{}

// NewMsgSwap builds the escrow leg of an exchange. A zero or nil amount means
// the whole balance of fromDenom.
func NewMsgSwap(sender, address, fromDenom, toDenom string, amount math.Int) *MsgSwap {
	if amount.IsNil() {
		amount = math.ZeroInt()
	}
	return &MsgSwap{
		Sender:    sender,
		Address:   address,
		FromDenom: fromDenom,
		ToDenom:   toDenom,
		Amount:    amount,
	}
}

// ValidateBasic performs stateless validation of the message.
//
// Whether a rate exists for the pair, whether the account holds the amount, and
// whether the exchange can cover the other side are all stateful and stay in the
// keeper.
func (msg *MsgSwap) ValidateBasic() error {
	if _, err := sdk.AccAddressFromBech32(msg.Sender); err != nil {
		return errorsmod.Wrapf(err, "invalid sender address (%s)", msg.Sender)
	}
	if _, err := sdk.AccAddressFromBech32(msg.Address); err != nil {
		return errorsmod.Wrapf(err, "invalid address (%s)", msg.Address)
	}
	if msg.Sender != msg.Address {
		return errorsmod.Wrapf(ErrUnauthorized, "expected %s got %s", msg.Sender, msg.Address)
	}
	if err := sdk.ValidateDenom(msg.FromDenom); err != nil {
		return errorsmod.Wrapf(ErrInvalidDenom, "from denom %q: %s", msg.FromDenom, err)
	}
	if err := sdk.ValidateDenom(msg.ToDenom); err != nil {
		return errorsmod.Wrapf(ErrInvalidDenom, "to denom %q: %s", msg.ToDenom, err)
	}
	if msg.FromDenom == msg.ToDenom {
		return errorsmod.Wrap(ErrSameDenom, msg.FromDenom)
	}
	// A nil Amount decodes from an absent field, and zero is the documented
	// "whole balance" form; only a negative one is malformed.
	if !msg.Amount.IsNil() && msg.Amount.IsNegative() {
		return errorsmod.Wrapf(ErrInsufficientAmount, "negative amount %s", msg.Amount)
	}
	return nil
}
