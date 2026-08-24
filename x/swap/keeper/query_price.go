package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/peersyst/cbdc-node/x/swap/types"
)

func (q Querier) Price(goCtx context.Context, req *types.QueryPriceRequest) (*types.QueryPriceResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	ctx := sdk.UnwrapSDKContext(goCtx)

	price, err := q.k.GetPrice(ctx, req.FromDenom, req.ToDenom)
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}

	return &types.QueryPriceResponse{Price: price}, nil
}

func (q Querier) Prices(goCtx context.Context, req *types.QueryPricesRequest) (*types.QueryPricesResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	ctx := sdk.UnwrapSDKContext(goCtx)

	prices := []types.Price{}
	pageRes, err := query.Paginate(q.k.priceStore(ctx), req.Pagination, func(_, value []byte) error {
		var price types.Price
		if err := q.k.cdc.Unmarshal(value, &price); err != nil {
			return err
		}
		prices = append(prices, price)
		return nil
	})
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}

	return &types.QueryPricesResponse{Prices: prices, Pagination: pageRes}, nil
}
