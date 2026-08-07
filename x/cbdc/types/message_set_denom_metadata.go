package types

import (
	"strings"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
)

var _ sdk.Msg = &MsgSetDenomMetadata{}

func NewMsgSetDenomMetadata(authority string, metadata banktypes.Metadata) *MsgSetDenomMetadata {
	return &MsgSetDenomMetadata{
		Authority: authority,
		Metadata:  metadata,
	}
}

// ValidateBasic performs stateless validation of the message.
func (msg *MsgSetDenomMetadata) ValidateBasic() error {
	if _, err := sdk.AccAddressFromBech32(msg.Authority); err != nil {
		return errorsmod.Wrapf(err, "invalid authority address (%s)", msg.Authority)
	}
	if err := msg.Metadata.Validate(); err != nil {
		return errorsmod.Wrap(ErrInvalidMetadata, err.Error())
	}
	return ValidateMetadataDisplayResolvable(msg.Metadata)
}

// ValidateMetadataDisplayResolvable rejects metadata whose decimals the erc20
// precompile cannot resolve. The precompile matches Display against the denom
// units to find the exponent, but for an ibc/ base it matches only the LAST
// '/'-separated segment of Display (the trace prefix is stripped). x/bank's
// Metadata.Validate only requires a unit named after the FULL Display, so a
// trace-qualified Display like transfer/client-0/uusd with no "uusd" unit
// passes SDK validation and still makes every decimals() call revert with
// "display denomination not found" — which is exactly the kind of mislabelled
// voucher this message exists to fix, so it must not be able to write one.
func ValidateMetadataDisplayResolvable(metadata banktypes.Metadata) error {
	display := metadata.Display
	if strings.HasPrefix(metadata.Base, "ibc/") {
		segments := strings.Split(metadata.Display, "/")
		display = segments[len(segments)-1]
	}
	for _, unit := range metadata.DenomUnits {
		if unit.Denom == display {
			return nil
		}
	}
	return errorsmod.Wrapf(
		ErrInvalidMetadata,
		"no denom unit named %q: for an ibc/ base the erc20 precompile resolves decimals by matching the last '/'-segment of display (%q) against a denom unit, so this metadata would make decimals() revert with \"display denomination not found\"",
		display, metadata.Display,
	)
}
