package keeper

import (
	"cosmossdk.io/math"
	"cosmossdk.io/store/prefix"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/peersyst/cbdc-node/x/swap/types"
)

// An exchange has two legs owned by two different accounts: the initiator's
// balance and the exchange address's. Neither can sign for the other, and
// x/group refuses a message whose signers are not all the executing policy, so
// one message cannot carry both. The legs are therefore separate messages joined
// by a PendingSwap entry, and MsgAssertSwapSettled is what stops a transaction
// committing with only one of them applied.
//
// Nothing is minted. Both sides are balances that already exist, which is why
// the exchange address running dry is a real failure rather than an impossibility.

// pendingStore holds escrowed-but-unpaid swaps, keyed by owning address.
func (k Keeper) pendingStore(ctx sdk.Context) prefix.Store {
	return prefix.NewStore(runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx)), types.PendingSwapKeyPrefix)
}

// GetPendingSwap returns the escrowed swap awaiting payout for address.
func (k Keeper) GetPendingSwap(ctx sdk.Context, address sdk.AccAddress) (types.PendingSwap, bool) {
	bz := k.pendingStore(ctx).Get(address.Bytes())
	if bz == nil {
		return types.PendingSwap{}, false
	}

	var pending types.PendingSwap
	k.cdc.MustUnmarshal(bz, &pending)
	return pending, true
}

func (k Keeper) setPendingSwap(ctx sdk.Context, pending types.PendingSwap) {
	addr := sdk.MustAccAddressFromBech32(pending.Address)
	k.pendingStore(ctx).Set(addr.Bytes(), k.cdc.MustMarshal(&pending))
}

func (k Keeper) deletePendingSwap(ctx sdk.Context, address sdk.AccAddress) {
	k.pendingStore(ctx).Delete(address.Bytes())
}

// GetAllPendingSwaps returns every escrowed swap awaiting payout.
func (k Keeper) GetAllPendingSwaps(ctx sdk.Context) []types.PendingSwap {
	iterator := storetypes.KVStorePrefixIterator(k.pendingStore(ctx), nil)
	defer iterator.Close()

	pending := []types.PendingSwap{}
	for ; iterator.Valid(); iterator.Next() {
		var p types.PendingSwap
		k.cdc.MustUnmarshal(iterator.Value(), &p)
		pending = append(pending, p)
	}
	return pending
}

// EscrowSwap moves amount of fromDenom out of address and records the exchange
// as pending. amount zero means the whole balance.
//
// It deliberately does not look at whether the exchange address can afford the
// payout: that is checked where the payout happens, against the balance at that
// moment, so the two cannot disagree.
func (k Keeper) EscrowSwap(
	ctx sdk.Context,
	address sdk.AccAddress,
	fromDenom, toDenom string,
	amount math.Int,
) (sdk.Coin, error) {
	if fromDenom == toDenom {
		return sdk.Coin{}, types.ErrSameDenom.Wrap(fromDenom)
	}

	exchange, err := k.ExchangeAddress(ctx)
	if err != nil {
		return sdk.Coin{}, err
	}
	// The exchange is the counterparty to every swap; swapping with itself would
	// move nothing while still writing pending state.
	if exchange.Equals(address) {
		return sdk.Coin{}, types.ErrSwapWithExchange.Wrap(address.String())
	}

	// A rate must be quotable for this direction — stored outright, or
	// derived from the reverse pair.
	if _, err := k.GetEffectivePrice(ctx, fromDenom, toDenom); err != nil {
		return sdk.Coin{}, err
	}

	if _, found := k.GetPendingSwap(ctx, address); found {
		return sdk.Coin{}, types.ErrPendingSwapExists.Wrap(address.String())
	}

	if k.bk.BlockedAddr(address) {
		return sdk.Coin{}, types.ErrBlockedAddr.Wrap(address.String())
	}

	balance := k.bk.GetBalance(ctx, address, fromDenom)
	if !balance.IsPositive() {
		return sdk.Coin{}, types.ErrZeroBalance.Wrapf("%s has no %s", address, fromDenom)
	}

	if amount.IsNil() || amount.IsZero() {
		amount = balance.Amount
	}
	if amount.IsNegative() {
		return sdk.Coin{}, types.ErrInsufficientAmount.Wrapf("negative amount %s", amount)
	}
	if amount.GT(balance.Amount) {
		return sdk.Coin{}, types.ErrInsufficientAmount.Wrapf("%s%s requested, %s held", amount, fromDenom, balance.Amount)
	}

	escrow := sdk.NewCoin(fromDenom, amount)
	if !k.bk.IsSendEnabledCoin(ctx, escrow) {
		return sdk.Coin{}, types.ErrSendDisabled.Wrap(escrow.Denom)
	}

	// Into the module account rather than straight to the exchange, so a swap
	// that is never paid out can be refunded without spending exchange reserves.
	if err := k.bk.SendCoinsFromAccountToModule(ctx, address, types.ModuleName, sdk.NewCoins(escrow)); err != nil {
		return sdk.Coin{}, err
	}

	k.setPendingSwap(ctx, types.PendingSwap{
		Address:   address.String(),
		FromDenom: fromDenom,
		ToDenom:   toDenom,
		Escrowed:  escrow,
	})

	return escrow, nil
}

// PaySwap completes a pending swap: it pays the owed denom from the exchange
// address and forwards the escrow to it.
//
// The rate is read here, not at escrow time, so the amount paid is the rate in
// force when the exchange actually settles.
func (k Keeper) PaySwap(ctx sdk.Context, payer, address sdk.AccAddress) (escrow, paid sdk.Coin, err error) {
	exchange, err := k.ExchangeAddress(ctx)
	if err != nil {
		return escrow, paid, err
	}
	if !exchange.Equals(payer) {
		return escrow, paid, types.ErrUnauthorizedPayer.Wrapf("expected %s got %s", exchange, payer)
	}

	pending, found := k.GetPendingSwap(ctx, address)
	if !found {
		return escrow, paid, types.ErrNoPendingSwap.Wrap(address.String())
	}
	escrow = pending.Escrowed

	price, err := k.GetEffectivePrice(ctx, pending.FromDenom, pending.ToDenom)
	if err != nil {
		return escrow, paid, err
	}

	// Truncated, not rounded: the exchange never pays out more than the escrowed
	// asset is worth. The remainder is at most one base unit of to_denom.
	amount := price.Price.MulInt(escrow.Amount).TruncateInt()
	if !amount.IsPositive() {
		return escrow, paid, types.ErrDustAmount.Wrapf("%s at rate %s", escrow, price.Price)
	}
	paid = sdk.NewCoin(pending.ToDenom, amount)

	if !k.bk.IsSendEnabledCoin(ctx, paid) {
		return escrow, paid, types.ErrSendDisabled.Wrap(paid.Denom)
	}

	// The exchange holds real inventory, so this is a genuine failure mode and
	// the whole point of the liquidity gate.
	held := k.bk.GetBalance(ctx, exchange, paid.Denom)
	if held.Amount.LT(paid.Amount) {
		return escrow, paid, types.ErrExchangeLiquidity.Wrapf("needs %s, holds %s", paid, held)
	}

	// Pay first, then take the escrow: if the payout fails there is nothing to
	// unwind, and the pending entry survives for a retry or a cancel.
	if err := k.bk.SendCoins(ctx, exchange, address, sdk.NewCoins(paid)); err != nil {
		return escrow, paid, err
	}
	if err := k.bk.SendCoinsFromModuleToAccount(ctx, types.ModuleName, exchange, sdk.NewCoins(escrow)); err != nil {
		return escrow, paid, err
	}

	k.deletePendingSwap(ctx, address)
	return escrow, paid, nil
}

// CancelSwap refunds an escrow that was never paid out. The refund comes from
// the module account, so a cancel can never reach exchange reserves.
func (k Keeper) CancelSwap(ctx sdk.Context, address sdk.AccAddress) (sdk.Coin, error) {
	pending, found := k.GetPendingSwap(ctx, address)
	if !found {
		return sdk.Coin{}, types.ErrNoPendingSwap.Wrap(address.String())
	}

	if err := k.bk.SendCoinsFromModuleToAccount(ctx, types.ModuleName, address, sdk.NewCoins(pending.Escrowed)); err != nil {
		return sdk.Coin{}, err
	}

	k.deletePendingSwap(ctx, address)
	return pending.Escrowed, nil
}
