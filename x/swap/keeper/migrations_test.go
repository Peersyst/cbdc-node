package keeper

import (
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/peersyst/cbdc-node/x/swap/types"
)

const (
	brl = "ibc/BC0861CE2A91345962D4F5141A3241CBBF06C8FE66A205ED7B21648588AAE547"
	dcb = "ibc/DCB1A8BFD29DE4F4DB665F85EBE8B0D7980DD5BAE5BF5EF901747A2B6FB0F018"
)

// setV1Price writes an entry the way v1 did — keyed by the quoted direction —
// which is the only way to produce the state the migration has to repair, since
// SetPrice can no longer represent it.
func setV1Price(t *testing.T, k *Keeper, ctx sdk.Context, price types.Price) {
	t.Helper()
	k.priceStore(ctx).Set(types.PriceKey(price.FromDenom, price.ToDenom), k.cdc.MustMarshal(&price))
}

// Mirrors the state found on the Honduras devnet: a pair quoted in both
// directions at rates 20x apart, plus a second pair quoted only in the order
// whose key has to move.
func TestMigrate1to2(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	setV1Price(t, k, ctx, types.NewPrice("ahnl", brl, math.LegacyMustNewDecFromStr("0.402")))
	setV1Price(t, k, ctx, types.NewPrice(brl, "ahnl", math.LegacyMustNewDecFromStr("50")))
	setV1Price(t, k, ctx, types.NewPrice(dcb, "ahnl", math.LegacyMustNewDecFromStr("2")))
	require.Len(t, k.GetAllPrices(ctx), 3)

	require.NoError(t, NewMigrator(*k).Migrate1to2(ctx))

	// The contradictory pair collapses to one entry, and the round trip that used
	// to gain 20x can no longer be expressed.
	require.Len(t, k.GetAllPrices(ctx), 2)

	forward, err := k.GetEffectivePrice(ctx, "ahnl", brl)
	require.NoError(t, err)
	back, err := k.GetEffectivePrice(ctx, brl, "ahnl")
	require.NoError(t, err)
	require.True(t, forward.Price.Mul(back.Price).LTE(math.LegacyOneDec()),
		"round trip gains value: %s * %s", forward.Price, back.Price)

	// The reverse-order-only pair kept its quoted direction and rate through the
	// rekey, rather than being dropped with its old key.
	moved, err := k.GetPrice(ctx, dcb, "ahnl")
	require.NoError(t, err)
	require.True(t, math.LegacyMustNewDecFromStr("2").Equal(moved.Price))

	derived, err := k.GetEffectivePrice(ctx, "ahnl", dcb)
	require.NoError(t, err)
	require.True(t, math.LegacyMustNewDecFromStr("0.5").Equal(derived.Price))
}

func TestMigrate1to2IsIdempotent(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	setV1Price(t, k, ctx, types.NewPrice(dcb, "ahnl", math.LegacyMustNewDecFromStr("2")))

	require.NoError(t, NewMigrator(*k).Migrate1to2(ctx))
	before := k.GetAllPrices(ctx)
	require.NoError(t, NewMigrator(*k).Migrate1to2(ctx))

	require.Equal(t, before, k.GetAllPrices(ctx))
}

func TestMigrate1to2OnEmptyStore(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	require.NoError(t, NewMigrator(*k).Migrate1to2(ctx))
	require.Empty(t, k.GetAllPrices(ctx))
}
