package keeper

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/peersyst/cbdc-node/x/swap/types"
)

func TestSetGetPrice(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	rate := math.LegacyMustNewDecFromStr("0.04")

	k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", rate))

	got, err := k.GetPrice(ctx, "mhnl", "uusd")
	require.NoError(t, err)
	require.Equal(t, "mhnl", got.FromDenom)
	require.Equal(t, "uusd", got.ToDenom)
	require.True(t, rate.Equal(got.Price))
}

func TestGetPriceNotFound(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	_, err := k.GetPrice(ctx, "mhnl", "uusd")
	require.ErrorIs(t, err, types.ErrPriceNotFound)
}

// GetPrice is the raw read: it reports only the direction that was quoted, even
// though the pair's single entry also answers for the opposite one. Inverting is
// GetEffectivePrice's job.
func TestGetPriceReverseNotDerived(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", math.LegacyMustNewDecFromStr("0.04")))

	_, err := k.GetPrice(ctx, "uusd", "mhnl")
	require.ErrorIs(t, err, types.ErrPriceNotFound)
}

func TestSetPriceOverwrites(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	updated := math.LegacyMustNewDecFromStr("0.05")

	k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", math.LegacyMustNewDecFromStr("0.04")))
	k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", updated))

	got, err := k.GetPrice(ctx, "mhnl", "uusd")
	require.NoError(t, err)
	require.True(t, updated.Equal(got.Price))
	require.Len(t, k.GetAllPrices(ctx), 1)
}

// Pairs whose denoms concatenate to the same string must not share a key.
// Without the length prefix in types.PriceKey these two would collide.
func TestPriceKeyNoCollision(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	first := math.LegacyMustNewDecFromStr("1")
	second := math.LegacyMustNewDecFromStr("2")

	k.SetPrice(ctx, types.NewPrice("abc", "defg", first))
	k.SetPrice(ctx, types.NewPrice("abcd", "efg", second))

	got, err := k.GetPrice(ctx, "abc", "defg")
	require.NoError(t, err)
	require.True(t, first.Equal(got.Price))

	got, err = k.GetPrice(ctx, "abcd", "efg")
	require.NoError(t, err)
	require.True(t, second.Equal(got.Price))

	require.Len(t, k.GetAllPrices(ctx), 2)
}

func TestGetAllPrices(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	require.Empty(t, k.GetAllPrices(ctx))

	k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", math.LegacyMustNewDecFromStr("0.04")))
	k.SetPrice(ctx, types.NewPrice("mhnl", "ubrl", math.LegacyMustNewDecFromStr("0.4")))

	require.Len(t, k.GetAllPrices(ctx), 2)
}

// Both orderings resolve to one store key, so re-quoting a pair the other way
// round replaces it. Without this, "mhnl -> uusd" at 0.04 could sit next to
// "uusd -> mhnl" at 50 and a round trip would gain value out of nothing.
func TestSetPriceReplacesReverseDirection(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	reverse := math.LegacyMustNewDecFromStr("25")

	k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", math.LegacyMustNewDecFromStr("0.04")))
	k.SetPrice(ctx, types.NewPrice("uusd", "mhnl", reverse))

	require.Len(t, k.GetAllPrices(ctx), 1)

	_, err := k.GetPrice(ctx, "mhnl", "uusd")
	require.ErrorIs(t, err, types.ErrPriceNotFound)

	got, err := k.GetPrice(ctx, "uusd", "mhnl")
	require.NoError(t, err)
	require.True(t, reverse.Equal(got.Price))
}

// The surviving entry is the only source for both legs, so the derived direction
// is exactly its inverse and a round trip cannot gain value.
func TestEffectivePriceRoundTripIsLossless(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", math.LegacyMustNewDecFromStr("0.04")))
	k.SetPrice(ctx, types.NewPrice("uusd", "mhnl", math.LegacyMustNewDecFromStr("50")))

	forward, err := k.GetEffectivePrice(ctx, "mhnl", "uusd")
	require.NoError(t, err)
	back, err := k.GetEffectivePrice(ctx, "uusd", "mhnl")
	require.NoError(t, err)

	// Truncation may lose a hair, but the product can never exceed one.
	require.True(t, forward.Price.Mul(back.Price).LTE(math.LegacyOneDec()),
		"round trip gains value: %s * %s", forward.Price, back.Price)
}

// Pairs that merely share a denom are independent and both survive.
func TestSetPriceKeepsUnrelatedPairs(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", math.LegacyMustNewDecFromStr("0.04")))
	k.SetPrice(ctx, types.NewPrice("mhnl", "ubrl", math.LegacyMustNewDecFromStr("0.4")))

	require.Len(t, k.GetAllPrices(ctx), 2)
}

// The invariant is structural, not a rule SetPrice remembers to apply: the two
// orderings of a pair name the same key, so however many times a pair is quoted
// in either direction, the store holds exactly one entry for it.
func TestPairKeyIsOrderInsensitive(t *testing.T) {
	require.Equal(t,
		types.PairKey("mhnl", "uusd"),
		types.PairKey("uusd", "mhnl"),
	)
	require.NotEqual(t,
		types.PairKey("mhnl", "uusd"),
		types.PairKey("mhnl", "ubrl"),
	)
}

func TestSetPriceNeverAccumulatesEntriesForOnePair(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	for i := range 5 {
		rate := math.LegacyNewDec(int64(i + 1))
		k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", rate))
		k.SetPrice(ctx, types.NewPrice("uusd", "mhnl", rate))
		require.Len(t, k.GetAllPrices(ctx), 1)
	}
}

// The raw read reports only the direction that was quoted, even though the entry
// answering it is shared with the opposite direction.
func TestGetPriceRejectsUnquotedDirection(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	k.SetPrice(ctx, types.NewPrice("uusd", "mhnl", math.LegacyMustNewDecFromStr("25")))

	_, err := k.GetPrice(ctx, "mhnl", "uusd")
	require.ErrorIs(t, err, types.ErrPriceNotFound)

	got, err := k.GetPrice(ctx, "uusd", "mhnl")
	require.NoError(t, err)
	require.True(t, math.LegacyMustNewDecFromStr("25").Equal(got.Price))
}
