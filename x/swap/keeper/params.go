package keeper

import (
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/peersyst/cbdc-node/x/swap/types"
)

// GetParams returns the module's parameter set. An unset store returns the
// defaults, which leave swapping disabled.
func (k Keeper) GetParams(ctx sdk.Context) types.Params {
	bz := runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx)).Get(types.ParamsKey)
	if bz == nil {
		return types.DefaultParams()
	}

	var params types.Params
	k.cdc.MustUnmarshal(bz, &params)
	return params
}

// SetParams writes the module's parameter set.
func (k Keeper) SetParams(ctx sdk.Context, params types.Params) {
	runtime.KVStoreAdapter(k.storeService.OpenKVStore(ctx)).Set(types.ParamsKey, k.cdc.MustMarshal(&params))
}

// ExchangeAddress returns the address that receives the incoming asset on a
// swap. It returns types.ErrExchangeAddressUnset when no address is configured,
// which is the state a chain starts in — the address is an x/group policy that
// does not exist at genesis.
func (k Keeper) ExchangeAddress(ctx sdk.Context) (sdk.AccAddress, error) {
	raw := k.GetParams(ctx).ExchangeAddress
	if raw == "" {
		return nil, types.ErrExchangeAddressUnset
	}

	addr, err := sdk.AccAddressFromBech32(raw)
	if err != nil {
		// Params are validated on the way in, so this is a corrupt store rather
		// than bad input.
		return nil, types.ErrInvalidExchangeAddress.Wrapf("%s: %s", raw, err)
	}
	return addr, nil
}
