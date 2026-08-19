package integration

import (
	ibctransfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
)

// IBC v2 (Eureka) tests

// TestIBCV2_TransferRouteWired verifies the IBC v2 (Eureka) wiring is active: the
// app constructs without panicking with SetRouterV2, the core IBC keeper exposes
// the v2 channel keeper, and the transfer port is routable — i.e. inbound v2
// packets on the transfer port have a module (the transferv2 -> ratelimitv2 ->
// erc20v2 stack) to dispatch to.
func (s *TestSuite) TestIBCV2_TransferRouteWired() {
	channelKeeperV2 := s.network.IBCKeeper().ChannelKeeperV2
	s.Require().NotNil(channelKeeperV2, "ChannelKeeperV2 must be constructed by ibckeeper.NewKeeper")
	s.Require().NotNil(channelKeeperV2.Router, "v2 router must be set via IBCKeeper.SetRouterV2")

	s.Require().True(channelKeeperV2.Router.HasRoute(ibctransfertypes.PortID),
		"v2 transfer port %q must be routable", ibctransfertypes.PortID)
	s.Require().NotNil(channelKeeperV2.Router.Route(ibctransfertypes.PortID),
		"v2 transfer route must resolve to a non-nil IBC module")
}
