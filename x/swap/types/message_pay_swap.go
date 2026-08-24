package types

import (
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

var (
	_ sdk.Msg = &MsgPaySwap{}
	_ sdk.Msg = &MsgCancelSwap{}
	_ sdk.Msg = &MsgAssertSwapSettled{}
)

func NewMsgPaySwap(sender, address string) *MsgPaySwap {
	return &MsgPaySwap{Sender: sender, Address: address}
}

// ValidateBasic performs stateless validation of the payout leg.
//
// That the sender is actually the configured exchange address is stateful and
// enforced in the keeper — this only checks the addresses are well formed and
// that the exchange is not paying itself.
func (msg *MsgPaySwap) ValidateBasic() error {
	if _, err := sdk.AccAddressFromBech32(msg.Sender); err != nil {
		return errorsmod.Wrapf(err, "invalid sender address (%s)", msg.Sender)
	}
	if _, err := sdk.AccAddressFromBech32(msg.Address); err != nil {
		return errorsmod.Wrapf(err, "invalid address (%s)", msg.Address)
	}
	if msg.Sender == msg.Address {
		return errorsmod.Wrap(ErrSwapWithExchange, msg.Address)
	}
	return nil
}

func NewMsgCancelSwap(sender string) *MsgCancelSwap {
	return &MsgCancelSwap{Sender: sender}
}

func (msg *MsgCancelSwap) ValidateBasic() error {
	if _, err := sdk.AccAddressFromBech32(msg.Sender); err != nil {
		return errorsmod.Wrapf(err, "invalid sender address (%s)", msg.Sender)
	}
	return nil
}

func NewMsgAssertSwapSettled(sender, address string) *MsgAssertSwapSettled {
	return &MsgAssertSwapSettled{Sender: sender, Address: address}
}

// ValidateBasic performs stateless validation of the settlement assertion.
//
// The sender is only a signer: anyone may assert, because the assertion cannot
// change state and its only effect is to fail a transaction that left an escrow
// unpaid.
func (msg *MsgAssertSwapSettled) ValidateBasic() error {
	if _, err := sdk.AccAddressFromBech32(msg.Sender); err != nil {
		return errorsmod.Wrapf(err, "invalid sender address (%s)", msg.Sender)
	}
	if _, err := sdk.AccAddressFromBech32(msg.Address); err != nil {
		return errorsmod.Wrapf(err, "invalid address (%s)", msg.Address)
	}
	return nil
}
