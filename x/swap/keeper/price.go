package keeper

import (
	"cosmossdk.io/math"
	"cosmossdk.io/store/prefix"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/peersyst/cbdc-node/x/swap/types"
)

// priceStore returns the store holding every Price, keyed by types.PairKey.
func (k Keeper) priceStore(ctx sdk.Context) prefix.Store {
	return prefix.NewStore(runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx)), types.PriceKeyPrefix)
}

// SetPrice writes the rate for a denom pair, replacing whatever was stored for
// that pair in EITHER direction: types.PairKey is shared by both orderings, so
// two contradictory rates for one pair cannot coexist.
func (k Keeper) SetPrice(ctx sdk.Context, price types.Price) {
	k.priceStore(ctx).Set(types.PairKey(price.FromDenom, price.ToDenom), k.cdc.MustMarshal(&price))
}

// GetPrice returns the rate STORED for an ordered denom pair, with no
// derivation. It returns types.ErrPriceNotFound when that exact direction has no
// rate, including when only the reverse pair does.
//
// Callers settling an exchange want GetEffectivePrice; this is the raw read.
func (k Keeper) GetPrice(ctx sdk.Context, fromDenom, toDenom string) (types.Price, error) {
	bz := k.priceStore(ctx).Get(types.PairKey(fromDenom, toDenom))
	if bz == nil {
		return types.Price{}, types.ErrPriceNotFound.Wrapf("%s -> %s", fromDenom, toDenom)
	}

	var price types.Price
	k.cdc.MustUnmarshal(bz, &price)
	// The entry is shared with the opposite direction; this read reports only the
	// direction actually quoted.
	if price.FromDenom != fromDenom || price.ToDenom != toDenom {
		return types.Price{}, types.ErrPriceNotFound.Wrapf("%s -> %s", fromDenom, toDenom)
	}
	return price, nil
}

// GetEffectivePrice returns the rate an exchange settles at, deriving the
// reverse direction when only one side of a pair is quoted.
//
// A pair is quoted in one direction and the opposite is 1/rate, so the halves
// cannot drift apart. The trade-off is that a derived inverse carries no spread:
// a stale rate is arbitrageable against the reserve until corrected. The division
// truncates, so a derived rate never pays out more than the exact inverse.
func (k Keeper) GetEffectivePrice(ctx sdk.Context, fromDenom, toDenom string) (types.Price, error) {
	bz := k.priceStore(ctx).Get(types.PairKey(fromDenom, toDenom))
	if bz == nil {
		return types.Price{}, types.ErrPriceNotFound.Wrapf("%s -> %s", fromDenom, toDenom)
	}

	var quoted types.Price
	k.cdc.MustUnmarshal(bz, &quoted)
	if quoted.FromDenom == fromDenom && quoted.ToDenom == toDenom {
		return quoted, nil
	}
	if !quoted.Price.IsPositive() {
		return types.Price{}, types.ErrInvalidPrice.Wrapf("%s -> %s", quoted.FromDenom, quoted.ToDenom)
	}

	return types.NewPrice(fromDenom, toDenom, math.LegacyOneDec().QuoTruncate(quoted.Price)), nil
}

// GetAllPrices returns every stored rate.
func (k Keeper) GetAllPrices(ctx sdk.Context) []types.Price {
	iterator := storetypes.KVStorePrefixIterator(k.priceStore(ctx), nil)
	defer iterator.Close()

	prices := []types.Price{}
	for ; iterator.Valid(); iterator.Next() {
		var price types.Price
		k.cdc.MustUnmarshal(iterator.Value(), &price)
		prices = append(prices, price)
	}
	return prices
}
