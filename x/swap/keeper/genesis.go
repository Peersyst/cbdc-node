package keeper

import (
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/peersyst/cbdc-node/x/swap/types"
)

// InitGenesis initializes the module's state from a provided genesis state.
func (k Keeper) InitGenesis(ctx sdk.Context, genState types.GenesisState) {
	k.SetParams(ctx, genState.Params)
	for _, price := range genState.Prices {
		k.SetPrice(ctx, price)
	}
	for _, pending := range genState.PendingSwaps {
		k.setPendingSwap(ctx, pending)
	}
}

// ExportGenesis returns the module's exported genesis
func (k Keeper) ExportGenesis(ctx sdk.Context) *types.GenesisState {
	genesis := types.DefaultGenesis()
	genesis.Prices = k.GetAllPrices(ctx)
	genesis.Params = k.GetParams(ctx)
	genesis.PendingSwaps = k.GetAllPendingSwaps(ctx)

	return genesis
}
