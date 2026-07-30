package integration

import (
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	abcitypes "github.com/cometbft/cometbft/abci/types"
	sdktypes "github.com/cosmos/cosmos-sdk/types"
	ratelimittypes "github.com/cosmos/ibc-apps/modules/rate-limiting/v10/types"
	transfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypes "github.com/cosmos/ibc-go/v10/modules/core/04-channel/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	ibctesting "github.com/cosmos/ibc-go/v10/testing"
	"github.com/peersyst/cbdc-node/app"
	"github.com/peersyst/cbdc-node/app/ibc/ratelimitv2guard"
	cbdccommon "github.com/peersyst/cbdc-node/testutil/integration/cbdc/common"
	cbdcintegration "github.com/peersyst/cbdc-node/testutil/integration/cbdc/integration"
	"github.com/stretchr/testify/require"
)

// TestIBCV2_RateLimitAppliesToMsgTransfer covers the send path users and the
// issuer actually take: MsgTransfer with a CLIENT id, which the transfer keeper
// auto-routes to v2. TestIBCV2_RateLimitAppliesToV2Sends drives MsgSendPacket
// directly and so skips the transfer msg server entirely.
//
// The exact-equality assertion is the point. MsgTransfer's v1 branch sends via
// the keeper's ICS4Wrapper -- which app.go re-points at the rate limit keeper --
// while its v2 branch (transferV2Packet) dispatches a MsgSendPacket through the
// msg router instead. If that ever changed to go through the ICS4Wrapper too,
// a v2 send would be metered twice: once there and once in ratelimitv2's
// OnSendPacket. Outflow would come back as 2*amount and this test would fail.
func TestIBCV2_RateLimitAppliesToMsgTransfer(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	appA := chainA.App.(*app.App)
	sender := chainA.SenderAccount.GetAddress()
	receiver := chainB.SenderAccount.GetAddress().String()

	addRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID, 1, 1)

	amount := sdkmath.NewInt(1_000_000)
	_, err := chainA.SendMsgs(v2MsgTransfer(chainA, path.EndpointA.ClientID, amount, sender.String(), receiver))
	require.NoError(t, err, "in-quota MsgTransfer over a client id must succeed")

	limit := getRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID)
	require.Equal(t, amount, limit.Flow.Outflow,
		"MsgTransfer on the v2 path must be metered exactly once")

	// Over quota: 1% of channel value is far below this. The v2 rate limit check
	// runs before transferv2 escrows, so this trips on quota, not on balance.
	overQuota := limit.Flow.ChannelValue.QuoRaw(2)
	_, err = chainA.SendMsgs(v2MsgTransfer(chainA, path.EndpointA.ClientID, overQuota, sender.String(), receiver))
	require.Error(t, err, "over-quota MsgTransfer must be rejected")
	require.Contains(t, err.Error(), "quota")

	limit = getRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID)
	require.Equal(t, amount, limit.Flow.Outflow, "rejected MsgTransfer must not be counted")
}

// TestIBCV2_RateLimitMetersV2Receives covers the inbound half of the v2 stack:
// ratelimitv2.OnRecvPacket must count a delivered packet against the receiving
// chain's client-keyed quota. Nothing else in the suite exercises inbound
// metering -- it had only been checked by hand on the devnet.
//
// The quota is registered on chain B against the VOUCHER denom, because that is
// what ParseDenomFromRecvPacket derives for a sink chain: the ibc hash of
// transfer/<destination client>/<base denom>.
func TestIBCV2_RateLimitMetersV2Receives(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	appB := chainB.App.(*app.App)
	sender := chainA.SenderAccount.GetAddress().String()
	receiver := chainB.SenderAccount.GetAddress()

	// A quota cannot be added against a denom with zero supply (ErrZeroChannelValue),
	// so seed the voucher with one delivered transfer first.
	seed := sdkmath.NewInt(100_000_000)
	packet := sendV2Transfer(t, path, seed, sender, receiver.String())
	require.NoError(t, path.EndpointB.MsgRecvPacket(packet))

	voucher := v2VoucherDenom(path.EndpointB.ClientID)
	addRateLimit(t, appB, chainB, voucher, path.EndpointB.ClientID, 50, 50)

	limit := getRateLimit(t, appB, chainB, voucher, path.EndpointB.ClientID)
	require.Equal(t, seed, limit.Flow.ChannelValue, "channel value is the voucher supply at registration")
	require.True(t, limit.Flow.Inflow.IsZero(), "inflow starts at zero")

	// In quota: 10% of a 50% allowance.
	inQuota := sdkmath.NewInt(10_000_000)
	packet = sendV2Transfer(t, path, inQuota, sender, receiver.String())
	require.NoError(t, path.EndpointB.MsgRecvPacket(packet))

	limit = getRateLimit(t, appB, chainB, voucher, path.EndpointB.ClientID)
	require.Equal(t, inQuota, limit.Flow.Inflow,
		"a delivered v2 packet must be counted against the receiving client's quota")
	require.Equal(t, seed.Add(inQuota),
		appB.BankKeeper.GetBalance(chainB.GetContext(), receiver, voucher).Amount,
		"receiver must hold both vouchers")
}

// TestIBCV2_RateLimitUndoneOnErrorAck is the round trip the devnet checked by
// hand and nothing guarded: an over-quota RECEIVE on chain B must not error the
// relayer's tx but write an error acknowledgement, and relaying that ack back to
// chain A must give the sender their funds AND their quota back.
//
// Without the undo, a remote rejection would permanently consume the sender's
// outbound quota for something that never moved.
func TestIBCV2_RateLimitUndoneOnErrorAck(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	appA := chainA.App.(*app.App)
	appB := chainB.App.(*app.App)
	sender := chainA.SenderAccount.GetAddress()
	receiver := chainB.SenderAccount.GetAddress()

	// Seed the voucher so a receive-side quota can be registered against it.
	seed := sdkmath.NewInt(100_000_000)
	packet := sendV2Transfer(t, path, seed, sender.String(), receiver.String())
	require.NoError(t, path.EndpointB.MsgRecvPacket(packet))

	voucher := v2VoucherDenom(path.EndpointB.ClientID)

	// Chain B accepts at most 1% inbound; chain A allows 50% outbound. The next
	// transfer is therefore fine to send and impossible to receive.
	addRateLimit(t, appB, chainB, voucher, path.EndpointB.ClientID, 1, 1)
	addRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID, 50, 50)

	amount := sdkmath.NewInt(50_000_000)
	senderBefore := appA.BankKeeper.GetBalance(chainA.GetContext(), sender, app.BaseDenom).Amount
	voucherBefore := appB.BankKeeper.GetBalance(chainB.GetContext(), receiver, voucher).Amount

	packet = sendV2Transfer(t, path, amount, sender.String(), receiver.String())

	limitA := getRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID)
	require.Equal(t, amount, limitA.Flow.Outflow, "send must be metered before the receive is attempted")
	require.Equal(t, senderBefore.Sub(amount),
		appA.BankKeeper.GetBalance(chainA.GetContext(), sender, app.BaseDenom).Amount,
		"sender must be debited on send")

	// The receive is rejected by chain B's quota. In v2 this is a soft failure:
	// the tx succeeds and the sentinel error acknowledgement is written.
	require.NoError(t, path.EndpointB.MsgRecvPacket(packet),
		"an over-quota receive must not error the relayer's tx, it must write an error ack")
	require.Equal(t, voucherBefore,
		appB.BankKeeper.GetBalance(chainB.GetContext(), receiver, voucher).Amount,
		"no voucher may be minted for a rejected receive")
	require.True(t, getRateLimit(t, appB, chainB, voucher, path.EndpointB.ClientID).Flow.Inflow.IsZero(),
		"a rejected receive must not be counted as inflow")

	// Relay the error ack home.
	errorAck := channeltypesv2.NewAcknowledgement(channeltypesv2.ErrorAcknowledgement[:])
	require.NoError(t, path.EndpointA.MsgAcknowledgePacket(packet, errorAck))

	limitA = getRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID)
	require.True(t, limitA.Flow.Outflow.IsZero(),
		"an error acknowledgement must undo the outflow, not leave the quota consumed")
	require.Equal(t, senderBefore,
		appA.BankKeeper.GetBalance(chainA.GetContext(), sender, app.BaseDenom).Amount,
		"sender must be refunded")

	// Negative control: the undo must be specific to error acks. A transfer that
	// is actually delivered must keep consuming its quota -- otherwise every
	// successful transfer would hand the allowance straight back and the outbound
	// limit would never bind at all.
	delivered := sdkmath.NewInt(500_000) // within chain B's 1% inbound allowance
	packet = sendV2Transfer(t, path, delivered, sender.String(), receiver.String())
	require.NoError(t, path.EndpointB.MsgRecvPacket(packet))

	successAck := channeltypesv2.NewAcknowledgement(
		channeltypes.NewResultAcknowledgement([]byte{byte(1)}).Acknowledgement())
	require.NoError(t, path.EndpointA.MsgAcknowledgePacket(packet, successAck),
		"the reconstructed success ack must match what chain B committed")

	require.Equal(t, delivered,
		getRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID).Flow.Outflow,
		"a successful acknowledgement must NOT undo the outflow")
}

// TestIBCV2_RateLimitUndoneOnTimeout is the other half of the undo: a packet
// nobody ever delivers must release the sender's quota when it times out, or a
// dead corridor would silently eat the outbound allowance.
func TestIBCV2_RateLimitUndoneOnTimeout(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	coord, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	appA := chainA.App.(*app.App)
	sender := chainA.SenderAccount.GetAddress()
	receiver := chainB.SenderAccount.GetAddress().String()

	addRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID, 50, 50)

	amount := sdkmath.NewInt(1_000_000)
	senderBefore := appA.BankKeeper.GetBalance(chainA.GetContext(), sender, app.BaseDenom).Amount

	packet := sendV2Transfer(t, path, amount, sender.String(), receiver)
	require.Equal(t, amount, getRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID).Flow.Outflow)

	// Move both chains past the packet's timeout without ever relaying it, then
	// refresh chain A's view of chain B so the non-receipt proof is provable at a
	// height whose timestamp is after the timeout.
	coord.IncrementTimeBy(2 * time.Hour)
	coord.CommitBlock(chainA, chainB)
	require.NoError(t, path.EndpointA.UpdateClient())

	// Advancing the clock must not be what clears the outflow -- the quota window
	// is 24h, so it is still open here. Without this the assertion below could
	// pass on an epoch reset rather than on the timeout undo.
	require.Equal(t, amount, getRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID).Flow.Outflow,
		"outflow must still be held before the timeout is relayed")

	require.NoError(t, path.EndpointA.MsgTimeoutPacket(packet))

	require.True(t, getRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID).Flow.Outflow.IsZero(),
		"a timed-out packet must release the outflow it reserved")
	require.Equal(t, senderBefore,
		appA.BankKeeper.GetBalance(chainA.GetContext(), sender, app.BaseDenom).Amount,
		"sender must be refunded on timeout")
}

// v2MsgTransfer builds a MsgTransfer aimed at a client id, which the transfer
// keeper auto-routes to v2. Note the timeout is unix SECONDS here; the v1 form of
// the same field is nanoseconds.
func v2MsgTransfer(source *ibctesting.TestChain, clientID string, amount sdkmath.Int, sender, receiver string) *transfertypes.MsgTransfer {
	return transfertypes.NewMsgTransfer(
		transfertypes.PortID, clientID,
		sdktypes.NewCoin(app.BaseDenom, amount),
		sender, receiver,
		clienttypes.ZeroHeight(),
		//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
		uint64(source.GetContext().BlockTime().Add(30*time.Minute).Unix()),
		"",
	)
}

// v2VoucherDenom is the ibc denom a base-denom transfer lands as on the receiving
// chain. In v2 the hop is the destination CLIENT id, not a channel id.
func v2VoucherDenom(destClientID string) string {
	return transfertypes.NewDenom(app.BaseDenom,
		transfertypes.NewHop(transfertypes.PortID, destClientID)).IBCDenom()
}

func addRateLimit(t *testing.T, a *app.App, chain *ibctesting.TestChain, denom, clientID string, maxSend, maxRecv int64) {
	t.Helper()
	require.NoError(t, a.RateLimitKeeper.AddRateLimit(chain.GetContext(), &ratelimittypes.MsgAddRateLimit{
		Denom:             denom,
		ChannelOrClientId: clientID,
		MaxPercentSend:    sdkmath.NewInt(maxSend),
		MaxPercentRecv:    sdkmath.NewInt(maxRecv),
		DurationHours:     24,
	}))
}

func getRateLimit(t *testing.T, a *app.App, chain *ibctesting.TestChain, denom, clientID string) ratelimittypes.RateLimit {
	t.Helper()
	limit, found := a.RateLimitKeeper.GetRateLimit(chain.GetContext(), denom, clientID)
	require.True(t, found, "rate limit for %s on %s must exist", denom, clientID)
	return limit
}

// TestIBCV2_UnratelimitedSendIsLoud covers the deploy-time trap: v2 rate limits
// are keyed by CLIENT id, separate from v1's channel-keyed quotas, so a v2 upgrade
// that forgets to add them leaves every v2 outflow unmetered -- and upstream
// ratelimitv2 stays completely silent about it (keeper/flow.go: "If there's no
// rate limit yet for this denom, no action is necessary"). ratelimitv2guard turns
// that silence into an event without blocking the transfer.
func TestIBCV2_UnratelimitedSendIsLoud(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	sender := chainA.SenderAccount.GetAddress().String()
	receiver := chainB.SenderAccount.GetAddress().String()
	amount := sdkmath.NewInt(1_000_000)

	// No rate limit configured: the send must still succeed AND announce the gap.
	res, err := chainA.SendMsgs(v2MsgTransfer(chainA, path.EndpointA.ClientID, amount, sender, receiver))
	require.NoError(t, err, "an unratelimited v2 send must not be blocked")
	require.True(t, hasUnratelimitedSendEvent(res.Events, app.BaseDenom, path.EndpointA.ClientID),
		"an uncovered v2 outflow must emit the loud signal event")
}

// TestIBCV2_RatelimitedSendIsQuiet is the negative control: once a client-keyed
// quota exists, the covered send must NOT emit the gap signal -- otherwise the
// signal would fire on every transfer and operators would learn to ignore it.
func TestIBCV2_RatelimitedSendIsQuiet(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 2)
	chainA, chainB := chains[0], chains[1]

	path := ibctesting.NewPath(chainA, chainB)
	path.SetupV2()

	appA := chainA.App.(*app.App)
	sender := chainA.SenderAccount.GetAddress().String()
	receiver := chainB.SenderAccount.GetAddress().String()

	addRateLimit(t, appA, chainA, app.BaseDenom, path.EndpointA.ClientID, 50, 50)

	amount := sdkmath.NewInt(1_000_000)
	res, err := chainA.SendMsgs(v2MsgTransfer(chainA, path.EndpointA.ClientID, amount, sender, receiver))
	require.NoError(t, err)
	require.False(t, hasUnratelimitedSendEvent(res.Events, app.BaseDenom, path.EndpointA.ClientID),
		"a send covered by a client-keyed quota must not emit the gap signal")
}

// hasUnratelimitedSendEvent reports whether the tx emitted the guard's gap signal
// for the given denom and client.
func hasUnratelimitedSendEvent(events []abcitypes.Event, denom, clientID string) bool {
	for _, e := range events {
		if e.Type != ratelimitv2guard.EventTypeUnratelimitedSend {
			continue
		}
		var gotDenom, gotClient string
		for _, a := range e.Attributes {
			switch a.Key {
			case ratelimitv2guard.AttributeKeyDenom:
				gotDenom = a.Value
			case ratelimitv2guard.AttributeKeyClientID:
				gotClient = a.Value
			}
		}
		if gotDenom == denom && gotClient == clientID {
			return true
		}
	}
	return false
}
