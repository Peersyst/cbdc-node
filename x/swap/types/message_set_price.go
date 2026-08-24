package types

import (
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

var _ sdk.Msg = &MsgSetPrice{}

func NewMsgSetPrice(sender, fromDenom, toDenom string, price math.LegacyDec) *MsgSetPrice {
	return &MsgSetPrice{
		Sender:    sender,
		FromDenom: fromDenom,
		ToDenom:   toDenom,
		Price:     price,
	}
}

// ValidateBasic performs stateless validation of the message.
//
// The sender is only checked for well-formedness. There is deliberately no
// authorization check anywhere in this path: any account can set any rate.
func (msg *MsgSetPrice) ValidateBasic() error {
	if _, err := sdk.AccAddressFromBech32(msg.Sender); err != nil {
		return errorsmod.Wrapf(err, "invalid sender address (%s)", msg.Sender)
	}
	return msg.ToPrice().Validate()
}

// ToPrice returns the Price this message stores.
func (msg *MsgSetPrice) ToPrice() Price {
	return NewPrice(msg.FromDenom, msg.ToDenom, msg.Price)
}
