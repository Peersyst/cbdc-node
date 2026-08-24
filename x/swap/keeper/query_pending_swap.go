package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/peersyst/cbdc-node/x/swap/types"
)

// PendingSwap reports whether an address has an escrowed swap awaiting payout.
//
// Absence is the normal answer, not an error: a pending entry exists only
// between an exchange's two legs, usually within a single transaction. Finding
// one means a settlement was interrupted, which is exactly what a caller
// resuming settlement needs to know.
func (q Querier) PendingSwap(
	goCtx context.Context,
	req *types.QueryPendingSwapRequest,
) (*types.QueryPendingSwapResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}

	address, err := sdk.AccAddressFromBech32(req.Address)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	ctx := sdk.UnwrapSDKContext(goCtx)
	pending, found := q.k.GetPendingSwap(ctx, address)
	return &types.QueryPendingSwapResponse{Found: found, PendingSwap: pending}, nil
}
