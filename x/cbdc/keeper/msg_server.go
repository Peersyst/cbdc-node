package keeper

import (
	"context"
	"slices"
	"strconv"

	"cosmossdk.io/errors"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/peersyst/cbdc-node/x/cbdc/types"
)

type msgServer struct {
	Keeper
}

// NewMsgServerImpl returns an implementation of the MsgServer interface
// for the provided Keeper.
func NewMsgServerImpl(keeper Keeper) types.MsgServer {
	return &msgServer{Keeper: keeper}
}

var _ types.MsgServer = msgServer{}

func (k msgServer) Mint(goCtx context.Context, msg *types.MsgMint) (*types.MsgMintResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	if owner := k.GetParams(ctx).Owner; owner != msg.Owner {
		return nil, errors.Wrapf(types.ErrUnauthorized, "expected %s got %s", owner, msg.Owner)
	}

	address, err := sdk.AccAddressFromBech32(msg.Address)
	if err != nil {
		return nil, err
	}

	if err := k.MintCoins(ctx, msg.Owner, address, msg.Amount); err != nil {
		return nil, err
	}

	return &types.MsgMintResponse{}, nil
}

func (k msgServer) Burn(goCtx context.Context, msg *types.MsgBurn) (*types.MsgBurnResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)

	if owner := k.GetParams(ctx).Owner; owner != msg.Owner {
		return nil, errors.Wrapf(types.ErrUnauthorized, "expected %s got %s", owner, msg.Owner)
	}

	address, err := sdk.AccAddressFromBech32(msg.Address)
	if err != nil {
		return nil, err
	}

	if err := k.BurnCoins(ctx, msg.Owner, address, msg.Amount); err != nil {
		return nil, err
	}

	return &types.MsgBurnResponse{}, nil
}

func (k msgServer) UpdateParams(goCtx context.Context, msg *types.MsgUpdateParams) (*types.MsgUpdateParamsResponse, error) {
	if k.authority != msg.Authority {
		return nil, errors.Wrapf(types.ErrUnauthorized, "expected %s got %s", k.authority, msg.Authority)
	}

	if err := msg.Params.Validate(); err != nil {
		return nil, err
	}

	ctx := sdk.UnwrapSDKContext(goCtx)
	before := k.GetParams(ctx).PausedIbcClients
	k.SetParams(ctx, msg.Params)

	// One event per corridor whose pause state changed, so operators can alarm
	// on both pause and unpause without diffing params themselves.
	for _, c := range msg.Params.PausedIbcClients {
		if !slices.Contains(before, c) {
			emitCorridorPause(ctx, c, true)
		}
	}
	for _, c := range before {
		if !slices.Contains(msg.Params.PausedIbcClients, c) {
			emitCorridorPause(ctx, c, false)
		}
	}

	return &types.MsgUpdateParamsResponse{}, nil
}

// emitCorridorPause announces that one corridor was paused or unpaused. See
// types.EventTypeCorridorPause for why the signal lives here and not at the
// enforcement point.
func emitCorridorPause(ctx sdk.Context, clientID string, paused bool) {
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeCorridorPause,
		sdk.NewAttribute(types.AttributeClientID, clientID),
		sdk.NewAttribute(types.AttributePaused, strconv.FormatBool(paused)),
	))
}

// SetDenomMetadata overwrites bank denom metadata. It exists because ibc-go
// synthesizes voucher metadata from the denom string alone and only writes it
// when none exists yet, so a voucher that arrives before its metadata is
// seeded is stuck with 0 decimals forever — this is the post-genesis
// correction path. It is gated on the gov authority rather than the mint/burn
// owner: how a currency presents itself is a monetary-presentation decision
// that should take a proposal, not an operational key.
func (k msgServer) SetDenomMetadata(goCtx context.Context, msg *types.MsgSetDenomMetadata) (*types.MsgSetDenomMetadataResponse, error) {
	if k.authority != msg.Authority {
		return nil, errors.Wrapf(types.ErrUnauthorized, "expected %s got %s", k.authority, msg.Authority)
	}

	if err := msg.Metadata.Validate(); err != nil {
		return nil, errors.Wrap(types.ErrInvalidMetadata, err.Error())
	}
	if err := types.ValidateMetadataDisplayResolvable(msg.Metadata); err != nil {
		return nil, err
	}

	ctx := sdk.UnwrapSDKContext(goCtx)
	k.bk.SetDenomMetaData(ctx, msg.Metadata)

	return &types.MsgSetDenomMetadataResponse{}, nil
}
