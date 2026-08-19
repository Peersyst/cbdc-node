// Package ratelimitv2guard makes the IBC v2 rate-limit gap observable.
//
// The upstream ratelimitv2 middleware (cosmos/ibc-apps rate-limiting) is a no-op
// when no rate limit is configured for a packet's (denom, client) pair: it lets
// the packet through unmetered and says nothing (keeper/flow.go: "If there's no
// rate limit yet for this denom, no action is necessary"). Because v2 quotas are
// keyed by CLIENT id -- separate from v1's CHANNEL-keyed quotas -- a v2 upgrade
// that forgets to add them leaves every v2 outflow entirely unlimited, silently.
//
// This middleware wraps ratelimitv2 and emits an event plus an error log whenever
// a v2 SEND flows without a matching client-keyed quota, turning that silent gap
// into a loud, queryable signal. It never blocks the packet: enforcement stays
// with ratelimitv2; this only observes.
package ratelimitv2guard

import (
	sdk "github.com/cosmos/cosmos-sdk/types"

	ratelimitkeeper "github.com/cosmos/ibc-apps/modules/rate-limiting/v10/keeper"
	ratelimittypes "github.com/cosmos/ibc-apps/modules/rate-limiting/v10/types"
	transfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	"github.com/cosmos/ibc-go/v10/modules/core/api"
)

// Event emitted when a v2 send is not covered by any client-keyed rate limit.
const (
	EventTypeUnratelimitedSend = "ibc_v2_unratelimited_send"
	AttributeKeyDenom          = "denom"
	AttributeKeyClientID       = "client_id"
	AttributeKeyAmount         = "amount"
)

// RateLimitChecker is the slice of the rate-limit keeper this guard needs. It is
// satisfied by ratelimitkeeper.Keeper, the same keeper ratelimitv2 enforces with.
type RateLimitChecker interface {
	GetRateLimit(ctx sdk.Context, denom, channelOrClientID string) (ratelimittypes.RateLimit, bool)
}

var _ api.IBCModule = (*IBCMiddleware)(nil)

// IBCMiddleware wraps a v2 IBCModule and reports outbound transfers that no
// client-keyed quota covers.
type IBCMiddleware struct {
	app    api.IBCModule
	keeper RateLimitChecker
}

// NewIBCMiddleware wraps app so its send path is checked for rate-limit coverage.
func NewIBCMiddleware(k RateLimitChecker, app api.IBCModule) IBCMiddleware {
	return IBCMiddleware{app: app, keeper: k}
}

func (im IBCMiddleware) OnSendPacket(
	ctx sdk.Context,
	sourceClient string,
	destinationClient string,
	sequence uint64,
	payload channeltypesv2.Payload,
	signer sdk.AccAddress,
) error {
	im.warnIfUnratelimited(ctx, sourceClient, payload)
	return im.app.OnSendPacket(ctx, sourceClient, destinationClient, sequence, payload, signer)
}

// warnIfUnratelimited emits a loud, on-chain signal when an outbound v2 transfer
// has no client-keyed quota. It derives the denom exactly as ratelimitv2 does --
// via the same exported ParseDenomFromSendPacket -- so the lookup here matches the
// key the enforcing middleware would use. It never alters the packet.
func (im IBCMiddleware) warnIfUnratelimited(ctx sdk.Context, sourceClient string, payload channeltypesv2.Payload) {
	data, err := transfertypes.UnmarshalPacketData(payload.Value, payload.Version, payload.Encoding)
	if err != nil {
		// Not a transfer payload we can read; ratelimitv2 surfaces the conversion error.
		return
	}
	denom := ratelimitkeeper.ParseDenomFromSendPacket(transfertypes.FungibleTokenPacketData{Denom: data.Token.Denom.Path()})
	if _, found := im.keeper.GetRateLimit(ctx, denom, sourceClient); found {
		return // a client-keyed quota exists; ratelimitv2 meters it
	}

	ctx.EventManager().EmitEvent(sdk.NewEvent(
		EventTypeUnratelimitedSend,
		sdk.NewAttribute(AttributeKeyDenom, denom),
		sdk.NewAttribute(AttributeKeyClientID, sourceClient),
		sdk.NewAttribute(AttributeKeyAmount, data.Token.Amount),
	))
	ctx.Logger().Error(
		"IBC v2 outbound transfer is not rate limited: no client-keyed quota configured for this denom/client",
		"denom", denom, "client_id", sourceClient, "amount", data.Token.Amount,
	)
}

func (im IBCMiddleware) OnRecvPacket(
	ctx sdk.Context,
	sourceClient string,
	destinationClient string,
	sequence uint64,
	payload channeltypesv2.Payload,
	relayer sdk.AccAddress,
) channeltypesv2.RecvPacketResult {
	return im.app.OnRecvPacket(ctx, sourceClient, destinationClient, sequence, payload, relayer)
}

func (im IBCMiddleware) OnTimeoutPacket(
	ctx sdk.Context,
	sourceClient string,
	destinationClient string,
	sequence uint64,
	payload channeltypesv2.Payload,
	relayer sdk.AccAddress,
) error {
	return im.app.OnTimeoutPacket(ctx, sourceClient, destinationClient, sequence, payload, relayer)
}

func (im IBCMiddleware) OnAcknowledgementPacket(
	ctx sdk.Context,
	sourceClient string,
	destinationClient string,
	sequence uint64,
	acknowledgement []byte,
	payload channeltypesv2.Payload,
	relayer sdk.AccAddress,
) error {
	return im.app.OnAcknowledgementPacket(ctx, sourceClient, destinationClient, sequence, acknowledgement, payload, relayer)
}
