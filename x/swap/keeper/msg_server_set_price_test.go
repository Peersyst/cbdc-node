package keeper

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/peersyst/cbdc-node/testutil/sample"
	"github.com/peersyst/cbdc-node/x/swap/types"
)

func TestMsgServerSetPrice(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	srv := NewMsgServerImpl(*k)
	rate := math.LegacyMustNewDecFromStr("0.04")
	sender := sample.AccAddress()

	_, err := srv.SetPrice(ctx, types.NewMsgSetPrice(sender, "mhnl", "uusd", rate))
	require.NoError(t, err)

	got, err := k.GetPrice(ctx, "mhnl", "uusd")
	require.NoError(t, err)
	require.True(t, rate.Equal(got.Price))
}

func TestMsgServerSetPriceEmitsEvent(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	srv := NewMsgServerImpl(*k)
	sender := sample.AccAddress()

	_, err := srv.SetPrice(ctx, types.NewMsgSetPrice(sender, "mhnl", "uusd", math.LegacyMustNewDecFromStr("0.04")))
	require.NoError(t, err)

	var found bool
	for _, ev := range ctx.EventManager().Events() {
		if ev.Type != types.EventTypeSetPrice {
			continue
		}
		found = true
		attrs := map[string]string{}
		for _, a := range ev.Attributes {
			attrs[a.Key] = a.Value
		}
		require.Equal(t, sender, attrs[types.AttributeSender])
		require.Equal(t, "mhnl", attrs[types.AttributeFromDenom])
		require.Equal(t, "uusd", attrs[types.AttributeToDenom])
		require.Equal(t, "0.040000000000000000", attrs[types.AttributePrice])
	}
	require.True(t, found, "expected a %s event", types.EventTypeSetPrice)
}

// The message is deliberately ungated: any account can set a rate, and any
// other account can overwrite it.
func TestMsgServerSetPriceIsUngated(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	srv := NewMsgServerImpl(*k)
	updated := math.LegacyMustNewDecFromStr("0.05")

	_, err := srv.SetPrice(ctx, types.NewMsgSetPrice(sample.AccAddress(), "mhnl", "uusd", math.LegacyMustNewDecFromStr("0.04")))
	require.NoError(t, err)

	_, err = srv.SetPrice(ctx, types.NewMsgSetPrice(sample.AccAddress(), "mhnl", "uusd", updated))
	require.NoError(t, err)

	got, err := k.GetPrice(ctx, "mhnl", "uusd")
	require.NoError(t, err)
	require.True(t, updated.Equal(got.Price))
}

// The msg server re-validates rather than trusting ValidateBasic to have run.
func TestMsgServerSetPriceRejectsInvalid(t *testing.T) {
	tt := []struct {
		name      string
		msg       *types.MsgSetPrice
		expectErr error
	}{
		{
			name:      "same denom",
			msg:       types.NewMsgSetPrice(sample.AccAddress(), "mhnl", "mhnl", math.LegacyMustNewDecFromStr("1")),
			expectErr: types.ErrSameDenom,
		},
		{
			name:      "zero price",
			msg:       types.NewMsgSetPrice(sample.AccAddress(), "mhnl", "uusd", math.LegacyZeroDec()),
			expectErr: types.ErrInvalidPrice,
		},
		{
			name:      "invalid denom",
			msg:       types.NewMsgSetPrice(sample.AccAddress(), "!!", "uusd", math.LegacyMustNewDecFromStr("1")),
			expectErr: types.ErrInvalidDenom,
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			k, ctx := priceOnlyKeeper(t)
			srv := NewMsgServerImpl(*k)

			_, err := srv.SetPrice(ctx, tc.msg)
			require.ErrorIs(t, err, tc.expectErr)
			require.Empty(t, k.GetAllPrices(ctx))
		})
	}
}

func TestGenesisRoundTrip(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	genState := types.GenesisState{Prices: []types.Price{
		types.NewPrice("mhnl", "uusd", math.LegacyMustNewDecFromStr("0.04")),
		types.NewPrice("mhnl", "ubrl", math.LegacyMustNewDecFromStr("0.4")),
	}}
	require.NoError(t, genState.Validate())

	k.InitGenesis(ctx, genState)
	exported := k.ExportGenesis(ctx)

	require.ElementsMatch(t, genState.Prices, exported.Prices)
	require.NoError(t, exported.Validate())
}
