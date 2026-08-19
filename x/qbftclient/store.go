package qbftclient

import (
	storetypes "cosmossdk.io/store/types"

	"github.com/cosmos/cosmos-sdk/codec"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	host "github.com/cosmos/ibc-go/v10/modules/core/24-host"
	"github.com/cosmos/ibc-go/v10/modules/core/exported"

	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// height wraps a QBFT block number in the Height shape ibc-go expects.
//
// The revision number is always zero: QBFT has no chain-restart protocol that
// would bump one, so there is no second dimension to carry.
func height(blockNumber uint64) clienttypes.Height {
	return clienttypes.NewHeight(0, blockNumber)
}

func setClientState(store storetypes.KVStore, cdc codec.BinaryCodec, cs *types.ClientState) {
	store.Set(host.ClientStateKey(), clienttypes.MustMarshalClientState(cdc, cs))
}

func getClientState(store storetypes.KVStore, cdc codec.BinaryCodec) (*types.ClientState, bool) {
	bz := store.Get(host.ClientStateKey())
	if len(bz) == 0 {
		return nil, false
	}
	cs, ok := clienttypes.MustUnmarshalClientState(cdc, bz).(*types.ClientState)
	return cs, ok
}

func setConsensusState(store storetypes.KVStore, cdc codec.BinaryCodec, cs *types.ConsensusState, h exported.Height) {
	store.Set(host.ConsensusStateKey(h), clienttypes.MustMarshalConsensusState(cdc, cs))
}

func getConsensusState(store storetypes.KVStore, cdc codec.BinaryCodec, h exported.Height) (*types.ConsensusState, bool) {
	bz := store.Get(host.ConsensusStateKey(h))
	if len(bz) == 0 {
		return nil, false
	}
	cs, ok := clienttypes.MustUnmarshalConsensusState(cdc, bz).(*types.ConsensusState)
	return cs, ok
}
