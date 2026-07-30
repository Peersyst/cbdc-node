// Package qbftclient adapts the Besu/QBFT verification core in
// x/qbftclient/types to ibc-go's light client interface.
//
// The split is deliberate: everything that decides whether a header or a proof is
// valid lives in the core and imports no ibc-go, so an ibc-go interface change
// rewrites this package and leaves the audited consensus logic untouched.
package qbftclient

import (
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"

	"github.com/cosmos/ibc-go/v10/modules/core/exported"

	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// RegisterInterfaces registers the QBFT client's concrete implementations of the
// ibc-go client interfaces. Without it the codec cannot unmarshal a client state
// or a client message into its interface type.
func RegisterInterfaces(registry codectypes.InterfaceRegistry) {
	registry.RegisterImplementations(
		(*exported.ClientState)(nil),
		&types.ClientState{},
	)
	registry.RegisterImplementations(
		(*exported.ConsensusState)(nil),
		&types.ConsensusState{},
	)
	registry.RegisterImplementations(
		(*exported.ClientMessage)(nil),
		&types.Header{},
	)
	registry.RegisterImplementations(
		(*exported.ClientMessage)(nil),
		&types.Misbehaviour{},
	)
}
