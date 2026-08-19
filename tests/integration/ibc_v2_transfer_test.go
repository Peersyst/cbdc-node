package integration

import (
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	sdktypes "github.com/cosmos/cosmos-sdk/types"
	ratelimittypes "github.com/cosmos/ibc-apps/modules/rate-limiting/v10/types"
	transfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	ibctesting "github.com/cosmos/ibc-go/v10/testing"
	"github.com/peersyst/cbdc-node/app"
	cbdccommon "github.com/peersyst/cbdc-node/testutil/integration/cbdc/common"
	cbdcintegration "github.com/peersyst/cbdc-node/testutil/integration/cbdc/integration"
	"github.com/stretchr/testify/require"
)

// TestIBCV2_SetupPath brings up two cbdc-node chains and completes the IBC v2
// (Eureka) path setup: a 07-tendermint client on each side plus the
// MsgRegisterCounterparty that replaces the v1 handshake.
func TestIBCV2_SetupPath(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	require.NotEmpty(t, path.EndpointA.ClientID, "client must be created on chain A")
	require.NotEmpty(t, path.EndpointB.ClientID, "client must be created on chain B")

	// The counterparty registration is what makes the v2 packet path usable.
	counterpartyA, ok := chainA.App.GetIBCKeeper().ClientV2Keeper.GetClientCounterparty(
		chainA.GetContext(), path.EndpointA.ClientID)
	require.True(t, ok, "chain A must have a registered counterparty")
	require.Equal(t, path.EndpointB.ClientID, counterpartyA.ClientId)

	counterpartyB, ok := chainB.App.GetIBCKeeper().ClientV2Keeper.GetClientCounterparty(
		chainB.GetContext(), path.EndpointB.ClientID)
	require.True(t, ok, "chain B must have a registered counterparty")
	require.Equal(t, path.EndpointA.ClientID, counterpartyB.ClientId)
}

// TestIBCV2_TransferAndReceive exercises a full IBC v2 transfer across two
// cbdc-node chains: send on A (escrow), relay and receive on B (voucher mint).
// This covers the receive half of the transferv2 -> ratelimitv2 -> erc20v2 stack,
// which the wiring test cannot reach.
func TestIBCV2_TransferAndReceive(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	appA := chainA.App.(*app.App)
	appB := chainB.App.(*app.App)

	amount := sdkmath.NewInt(1_000_000)
	sender := chainA.SenderAccount.GetAddress()
	receiver := chainB.SenderAccount.GetAddress()

	senderBalanceBefore := appA.BankKeeper.GetBalance(chainA.GetContext(), sender, app.BaseDenom)
	require.True(t, senderBalanceBefore.Amount.GTE(amount), "sender must be funded")

	packet := sendV2Transfer(t, path, amount, sender.String(), receiver.String())

	// Sending escrows on the source chain.
	escrow := appA.TransferKeeper.GetTotalEscrowForDenom(chainA.GetContext(), app.BaseDenom)
	require.Equal(t, amount, escrow.Amount, "sent amount must be escrowed on chain A")

	// Relay to chain B.
	require.NoError(t, path.EndpointB.MsgRecvPacket(packet), "chain B must accept the v2 packet")

	// The voucher denom on the receiving side is prefixed with the destination
	// port and, in v2, the destination client id.
	voucher := transfertypes.NewDenom(app.BaseDenom,
		transfertypes.NewHop(transfertypes.PortID, path.EndpointB.ClientID))
	received := appB.BankKeeper.GetBalance(chainB.GetContext(), receiver, voucher.IBCDenom())
	require.Equal(t, amount, received.Amount, "receiver must hold the minted voucher on chain B")
}

// TestIBCV2_ReceiveRegistersERC20 asserts the erc20 v2 middleware converts an
// inbound voucher into its ERC20 representation, i.e. that a token pair is
// registered for the received IBC denom.
func TestIBCV2_ReceiveRegistersERC20(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	appB := chainB.App.(*app.App)
	amount := sdkmath.NewInt(500_000)

	packet := sendV2Transfer(t, path, amount,
		chainA.SenderAccount.GetAddress().String(), chainB.SenderAccount.GetAddress().String())
	require.NoError(t, path.EndpointB.MsgRecvPacket(packet))

	voucher := transfertypes.NewDenom(app.BaseDenom,
		transfertypes.NewHop(transfertypes.PortID, path.EndpointB.ClientID))
	ibcDenom := voucher.IBCDenom()

	require.True(t, appB.Erc20Keeper.IsDenomRegistered(chainB.GetContext(), ibcDenom),
		"erc20 v2 middleware must register a token pair for the received denom %s", ibcDenom)

	// Negative control: registration must be specific to the denom that arrived,
	// otherwise the assertion above proves nothing.
	require.False(t, appB.Erc20Keeper.IsDenomRegistered(chainB.GetContext(), "ibc/DEADBEEF"),
		"an unrelated denom must not be registered")
}

// TestIBCV2_RateLimitAppliesToV2Sends proves the rate-limit middleware engages on
// the v2 path and that quotas are keyed by CLIENT id, not channel id: ratelimitv2
// converts the v2 packet into a v1 packet whose SourceChannel is the source
// client. A v1-style channel-keyed quota therefore does not cover v2 traffic.
func TestIBCV2_RateLimitAppliesToV2Sends(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	appA := chainA.App.(*app.App)
	sender := chainA.SenderAccount.GetAddress()
	receiver := chainB.SenderAccount.GetAddress().String()

	// Quota is registered against the client id, which is what the v2 path uses.
	require.NoError(t, appA.RateLimitKeeper.AddRateLimit(chainA.GetContext(), &ratelimittypes.MsgAddRateLimit{
		Denom:             app.BaseDenom,
		ChannelOrClientId: path.EndpointA.ClientID,
		MaxPercentSend:    sdkmath.NewInt(1),
		MaxPercentRecv:    sdkmath.NewInt(1),
		DurationHours:     24,
	}))

	limit, found := appA.RateLimitKeeper.GetRateLimit(chainA.GetContext(), app.BaseDenom, path.EndpointA.ClientID)
	require.True(t, found, "rate limit must be stored against the client id")
	require.True(t, limit.Flow.Outflow.IsZero(), "outflow starts at zero")

	// An in-quota v2 send is metered.
	inQuota := sdkmath.NewInt(1_000_000)
	packet := sendV2Transfer(t, path, inQuota, sender.String(), receiver)
	require.NoError(t, path.EndpointB.MsgRecvPacket(packet))

	limit, found = appA.RateLimitKeeper.GetRateLimit(chainA.GetContext(), app.BaseDenom, path.EndpointA.ClientID)
	require.True(t, found)
	require.Equal(t, inQuota, limit.Flow.Outflow,
		"v2 send must be counted against the client-keyed quota")

	// An over-quota v2 send is rejected: 1% of channel value is far below this.
	overQuota := limit.Flow.ChannelValue.QuoRaw(2)
	transferData := transfertypes.NewFungibleTokenPacketData(
		app.BaseDenom, overQuota.String(), sender.String(), receiver, "")
	bz := chainA.Codec.MustMarshal(&transferData)
	payload := channeltypesv2.NewPayload(
		transfertypes.PortID, transfertypes.PortID,
		transfertypes.V1, transfertypes.EncodingProtobuf, bz,
	)
	//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
	timeout := uint64(chainA.GetContext().BlockTime().Add(30 * time.Minute).Unix())

	_, err := path.EndpointA.MsgSendPacket(timeout, payload)
	require.Error(t, err, "over-quota v2 send must be rejected")
	require.Contains(t, err.Error(), "quota")

	// The rejected send must not have moved the accounting.
	limit, found = appA.RateLimitKeeper.GetRateLimit(chainA.GetContext(), app.BaseDenom, path.EndpointA.ClientID)
	require.True(t, found)
	require.Equal(t, inQuota, limit.Flow.Outflow, "rejected send must not be counted")
}

// sendV2Transfer builds an ICS20 payload for the base denom and sends it from
// endpoint A over the v2 packet path, returning the resulting packet.
//
// The source chain is taken from the path rather than passed in: this always
// sends via path.EndpointA, so accepting a chain argument would let a caller pass
// chain B and silently get a packet sent from chain A but stamped with chain B's
// clock.
func sendV2Transfer(
	t *testing.T,
	path *ibctesting.Path,
	amount sdkmath.Int,
	sender, receiver string,
) channeltypesv2.Packet {
	t.Helper()

	source := path.EndpointA.Chain
	coin := sdktypes.NewCoin(app.BaseDenom, amount)
	transferData := transfertypes.NewFungibleTokenPacketData(coin.Denom, coin.Amount.String(), sender, receiver, "")
	bz := source.Codec.MustMarshal(&transferData)
	payload := channeltypesv2.NewPayload(
		transfertypes.PortID, transfertypes.PortID,
		transfertypes.V1, transfertypes.EncodingProtobuf, bz,
	)

	// v2 timeouts are unix SECONDS and must be within MaxTimeoutDelta (24h).
	//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
	timeout := uint64(source.GetContext().BlockTime().Add(30 * time.Minute).Unix())

	packet, err := path.EndpointA.MsgSendPacket(timeout, payload)
	require.NoError(t, err, "v2 packet send must succeed")
	return packet
}
