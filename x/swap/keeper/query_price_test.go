package keeper

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/types/query"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/peersyst/cbdc-node/x/swap/types"
)

func TestQueryPrice(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	q := NewQuerier(*k)
	rate := math.LegacyMustNewDecFromStr("0.04")

	k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", rate))

	res, err := q.Price(ctx, &types.QueryPriceRequest{FromDenom: "mhnl", ToDenom: "uusd"})
	require.NoError(t, err)
	require.True(t, rate.Equal(res.Price.Price))

	_, err = q.Price(ctx, &types.QueryPriceRequest{FromDenom: "uusd", ToDenom: "mhnl"})
	require.Equal(t, codes.NotFound, status.Code(err))
}

func TestQueryPrices(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	q := NewQuerier(*k)

	k.SetPrice(ctx, types.NewPrice("mhnl", "uusd", math.LegacyMustNewDecFromStr("0.04")))
	k.SetPrice(ctx, types.NewPrice("mhnl", "ubrl", math.LegacyMustNewDecFromStr("0.4")))

	res, err := q.Prices(ctx, &types.QueryPricesRequest{})
	require.NoError(t, err)
	require.Len(t, res.Prices, 2)

	paged, err := q.Prices(ctx, &types.QueryPricesRequest{Pagination: &query.PageRequest{Limit: 1, CountTotal: true}})
	require.NoError(t, err)
	require.Len(t, paged.Prices, 1)
	require.Equal(t, uint64(2), paged.Pagination.Total)
}
