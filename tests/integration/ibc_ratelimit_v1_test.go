package integration

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	sdktypes "github.com/cosmos/cosmos-sdk/types"
	ratelimittypes "github.com/cosmos/ibc-apps/modules/rate-limiting/v10/types"
	transfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	ibctesting "github.com/cosmos/ibc-go/v10/testing"
	"github.com/peersyst/cbdc-node/app"
	cbdccommon "github.com/peersyst/cbdc-node/testutil/integration/cbdc/common"
	cbdcintegration "github.com/peersyst/cbdc-node/testutil/integration/cbdc/integration"
	"github.com/stretchr/testify/require"
)

// TestIBCV1_OutboundRateLimitEnforced guards the transfer keeper's ICS4Wrapper
// wiring. The keeper is constructed with the channel keeper as its ICS4Wrapper,
// which sends straight to core IBC; unless it is re-pointed at the rate limit
// keeper afterwards, outbound v1 transfers bypass quota enforcement entirely
// while inbound stays limited.
func TestIBCV1_OutboundRateLimitEnforced(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	// Default path config uses the mock port, which this app does not route.
	path.EndpointA.ChannelConfig.PortID = transfertypes.PortID
	path.EndpointB.ChannelConfig.PortID = transfertypes.PortID
	path.EndpointA.ChannelConfig.Version = transfertypes.V1
	path.EndpointB.ChannelConfig.Version = transfertypes.V1
	path.Setup() // v1: connection + channel handshake

	appA := chainA.App.(*app.App)
	sender := chainA.SenderAccount.GetAddress()
	receiver := chainB.SenderAccount.GetAddress()

	// v1 quotas are keyed by channel id.
	require.NoError(t, appA.RateLimitKeeper.AddRateLimit(chainA.GetContext(), &ratelimittypes.MsgAddRateLimit{
		Denom:             app.BaseDenom,
		ChannelOrClientId: path.EndpointA.ChannelID,
		MaxPercentSend:    sdkmath.NewInt(1),
		MaxPercentRecv:    sdkmath.NewInt(1),
		DurationHours:     24,
	}))

	limit, found := appA.RateLimitKeeper.GetRateLimit(chainA.GetContext(), app.BaseDenom, path.EndpointA.ChannelID)
	require.True(t, found)

	// Over the 1% quota but within the sender's balance: on the v1 path the escrow
	// (and so the balance check) happens before the ICS4Wrapper send.
	overQuota := limit.Flow.ChannelValue.QuoRaw(10)
	msg := transfertypes.NewMsgTransfer(
		transfertypes.PortID,
		path.EndpointA.ChannelID,
		sdktypes.NewCoin(app.BaseDenom, overQuota),
		sender.String(),
		receiver.String(),
		clienttypes.ZeroHeight(),
		//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
		uint64(chainA.GetContext().BlockTime().UnixNano())+uint64(1e12),
		"",
	)

	_, err := chainA.SendMsgs(msg)
	require.Error(t, err, "outbound v1 transfer above quota must be rejected")
	require.Contains(t, err.Error(), "quota")

	// And an in-quota send must be metered rather than ignored.
	inQuota := sdkmath.NewInt(1_000_000)
	msg.Token = sdktypes.NewCoin(app.BaseDenom, inQuota)
	_, err = chainA.SendMsgs(msg)
	require.NoError(t, err, "in-quota outbound v1 transfer must succeed")

	limit, found = appA.RateLimitKeeper.GetRateLimit(chainA.GetContext(), app.BaseDenom, path.EndpointA.ChannelID)
	require.True(t, found)
	require.Equal(t, inQuota, limit.Flow.Outflow,
		"outbound v1 transfer must be counted against the quota")
}
