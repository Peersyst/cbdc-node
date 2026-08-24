package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/peersyst/cbdc-node/x/swap/types"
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

// SetPrice stores the exchange rate for an ordered denom pair.
//
// There is no authorization check: any account that can pay the fee can set any
// rate, and can overwrite one another account set. That is deliberate for now.
func (k msgServer) SetPrice(goCtx context.Context, msg *types.MsgSetPrice) (*types.MsgSetPriceResponse, error) {
	price := msg.ToPrice()

	// Re-checked here rather than relied on from ValidateBasic, so nothing can
	// reach the store through a path that skips it.
	if err := price.Validate(); err != nil {
		return nil, err
	}

	ctx := sdk.UnwrapSDKContext(goCtx)
	k.Keeper.SetPrice(ctx, price)

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeSetPrice,
			sdk.NewAttribute(types.AttributeSender, msg.Sender),
			sdk.NewAttribute(types.AttributeFromDenom, price.FromDenom),
			sdk.NewAttribute(types.AttributeToDenom, price.ToDenom),
			sdk.NewAttribute(types.AttributePrice, price.Price.String()),
		),
	)

	return &types.MsgSetPriceResponse{}, nil
}

// Swap escrows the incoming leg of an exchange. It pays nothing out — the payout
// comes from the exchange address, which cannot be a signer here.
//
// The address must be the signer: an account can only swap its own funds.
func (k msgServer) Swap(goCtx context.Context, msg *types.MsgSwap) (*types.MsgSwapResponse, error) {
	if msg.Sender != msg.Address {
		return nil, types.ErrUnauthorized.Wrapf("expected %s got %s", msg.Sender, msg.Address)
	}

	address, err := sdk.AccAddressFromBech32(msg.Address)
	if err != nil {
		return nil, err
	}

	ctx := sdk.UnwrapSDKContext(goCtx)
	escrowed, err := k.Keeper.EscrowSwap(ctx, address, msg.FromDenom, msg.ToDenom, msg.Amount)
	if err != nil {
		return nil, err
	}

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeSwap,
			sdk.NewAttribute(types.AttributeAddress, msg.Address),
			sdk.NewAttribute(types.AttributeFromDenom, msg.FromDenom),
			sdk.NewAttribute(types.AttributeToDenom, msg.ToDenom),
			sdk.NewAttribute(types.AttributeEscrowed, escrowed.String()),
		),
	)

	return &types.MsgSwapResponse{}, nil
}

// PaySwap completes a pending swap from the exchange address's own balance.
func (k msgServer) PaySwap(goCtx context.Context, msg *types.MsgPaySwap) (*types.MsgPaySwapResponse, error) {
	payer, err := sdk.AccAddressFromBech32(msg.Sender)
	if err != nil {
		return nil, err
	}
	address, err := sdk.AccAddressFromBech32(msg.Address)
	if err != nil {
		return nil, err
	}

	ctx := sdk.UnwrapSDKContext(goCtx)
	escrowed, paid, err := k.Keeper.PaySwap(ctx, payer, address)
	if err != nil {
		return nil, err
	}

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypePaySwap,
			sdk.NewAttribute(types.AttributeAddress, msg.Address),
			sdk.NewAttribute(types.AttributeEscrowed, escrowed.String()),
			sdk.NewAttribute(types.AttributePaid, paid.String()),
		),
	)

	return &types.MsgPaySwapResponse{}, nil
}

// CancelSwap refunds an escrow that was never paid out.
func (k msgServer) CancelSwap(goCtx context.Context, msg *types.MsgCancelSwap) (*types.MsgCancelSwapResponse, error) {
	address, err := sdk.AccAddressFromBech32(msg.Sender)
	if err != nil {
		return nil, err
	}

	ctx := sdk.UnwrapSDKContext(goCtx)
	refunded, err := k.Keeper.CancelSwap(ctx, address)
	if err != nil {
		return nil, err
	}

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeCancelSwap,
			sdk.NewAttribute(types.AttributeAddress, msg.Sender),
			sdk.NewAttribute(types.AttributeEscrowed, refunded.String()),
		),
	)

	return &types.MsgCancelSwapResponse{}, nil
}

// AssertSwapSettled fails if the address still has an escrow awaiting payout.
//
// This is the only thing making a settlement transaction atomic. x/group runs a
// proposal's messages in a cached context and returns success from MsgExec even
// when the inner message failed, so two MsgExec in one transaction cannot revert
// each other. A failing top-level message can, which is what this is for.
func (k msgServer) AssertSwapSettled(
	goCtx context.Context,
	msg *types.MsgAssertSwapSettled,
) (*types.MsgAssertSwapSettledResponse, error) {
	address, err := sdk.AccAddressFromBech32(msg.Address)
	if err != nil {
		return nil, err
	}

	ctx := sdk.UnwrapSDKContext(goCtx)
	if _, found := k.Keeper.GetPendingSwap(ctx, address); found {
		return nil, types.ErrSwapNotSettled.Wrap(msg.Address)
	}

	return &types.MsgAssertSwapSettledResponse{}, nil
}

// UpdateParams sets the module params. Only the governance authority may call
// it — the exchange address decides where every future swap's collateral lands,
// so it is not left ungated the way SetPrice is.
func (k msgServer) UpdateParams(goCtx context.Context, msg *types.MsgUpdateParams) (*types.MsgUpdateParamsResponse, error) {
	if msg.Authority != k.Keeper.Authority() {
		return nil, types.ErrInvalidAuthority.Wrapf("expected %s got %s", k.Keeper.Authority(), msg.Authority)
	}
	if err := msg.Params.Validate(); err != nil {
		return nil, err
	}

	ctx := sdk.UnwrapSDKContext(goCtx)
	k.Keeper.SetParams(ctx, msg.Params)

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeUpdateParams,
			sdk.NewAttribute(types.AttributeExchangeAddress, msg.Params.ExchangeAddress),
		),
	)

	return &types.MsgUpdateParamsResponse{}, nil
}
