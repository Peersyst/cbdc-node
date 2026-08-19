package keeper

import (
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/peersyst/cbdc-node/x/cbdc/types"
)

// GetParams get all parameters as types.Params
func (k Keeper) GetParams(ctx sdk.Context) (params types.Params) {
	k.paramstore.GetParamSet(ctx, &params)
	return params
}

// SetParams set the params
func (k Keeper) SetParams(ctx sdk.Context, params types.Params) {
	k.paramstore.SetParamSet(ctx, &params)
}

// IsIBCClientPaused reports whether governance has halted transfers on clientID.
//
// It is the read side of the corridor emergency stop; app/ibc/corridorpause holds
// the enforcement, and the parameter it reads is gov-controlled via
// MsgUpdateParams — deliberately, since the alternatives all sat with the wrong
// authority or were too blunt.
func (k Keeper) IsIBCClientPaused(ctx sdk.Context, clientID string) bool {
	return k.GetParams(ctx).IsIBCClientPaused(clientID)
}
