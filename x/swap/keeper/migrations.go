package keeper

import (
	"bytes"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/peersyst/cbdc-node/x/swap/types"
)

// Migrator handles in-place store migrations for the module.
type Migrator struct {
	keeper Keeper
}

func NewMigrator(k Keeper) Migrator {
	return Migrator{keeper: k}
}

// Migrate1to2 rekeys prices from v1's per-direction keys onto types.PairKey, so
// the two directions of a pair share one entry.
//
// Where a pair held both directions, the one already in canonical order wins.
// That tie-break is arbitrary: a pair that disagreed with itself had no correct
// rate to preserve, and the survivor must be re-quoted afterwards.
func (m Migrator) Migrate1to2(ctx sdk.Context) error {
	store := m.keeper.priceStore(ctx)

	// Collected up front: rekeying writes into the prefix being iterated.
	type entry struct {
		key   []byte
		price types.Price
	}
	var entries []entry

	iterator := storetypes.KVStorePrefixIterator(store, nil)
	for ; iterator.Valid(); iterator.Next() {
		var price types.Price
		if err := m.keeper.cdc.Unmarshal(iterator.Value(), &price); err != nil {
			iterator.Close()
			return err
		}
		entries = append(entries, entry{key: bytes.Clone(iterator.Key()), price: price})
	}
	if err := iterator.Close(); err != nil {
		return err
	}

	for _, e := range entries {
		canonical := types.PairKey(e.price.FromDenom, e.price.ToDenom)
		if bytes.Equal(e.key, canonical) {
			continue
		}
		// Present only if the pair also held its canonical direction, which the
		// loop never deletes.
		if !store.Has(canonical) {
			store.Set(canonical, m.keeper.cdc.MustMarshal(&e.price))
		}
		store.Delete(e.key)
	}

	return nil
}
