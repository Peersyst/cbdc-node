// Package corridorpause gives governance an emergency stop for an IBC corridor.
//
// Why it exists: x/cbdc's issuance_paused switch is checked only in the module's
// own mint and burn path (keeper/mint.go, keeper/burn.go). It does not touch the
// transfer module, IBC, or the bank send path — so with issuance paused, the
// central bank cannot mint, while tokens continue to flow across every corridor.
// For an incident where the corridor itself is the problem, the switch everyone
// reaches for did nothing.
//
// The levers that existed before this one were all wrong in some way: emptying
// allowed_relayers works but is signed by the client creator rather than
// governance; rate limits are percentage quotas meant for shaping flow, and
// cannot exist before a denom has supply; freezing the client needs genuine
// misbehavior evidence; and disabling bank sends for the denom also stops every
// domestic transfer.
//
// This middleware is the missing lever: gov-controlled, per-corridor, and it
// stops both directions.
package corridorpause

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	"github.com/cosmos/ibc-go/v10/modules/core/api"
)

// EventTypeRecvPaused is emitted when an inbound packet is rejected on a paused
// corridor. ibc-go runs OnRecvPacket in a cached context and, on failure,
// discards the cache but re-emits its events through ConvertToErrorEvents,
// which prefixes both the type and every attribute key. What lands on chain is
// therefore type "ibccallbackerror-ibc_corridor_recv_paused" with attributes
// "ibccallbackerror-client_id" and "ibccallbackerror-sequence" -- alarms must
// subscribe to the prefixed names; the middleware cannot avoid the prefix.
//
// The send side deliberately emits nothing: OnSendPacket refuses by returning
// an error, which fails the whole transaction, and baseapp keeps only ante
// events for a failed tx -- anything emitted by the message itself is dropped.
// x/cbdc emits cbdc_corridor_pause at the governance action instead, which is
// the reliable signal for both directions.
const (
	EventTypeRecvPaused  = "ibc_corridor_recv_paused"
	AttributeKeyClientID = "client_id"
	AttributeKeySequence = "sequence"
)

// ParamsGetter is the slice of the cbdc keeper this middleware needs. Keeping it
// to one method means the middleware can be tested without a keeper.
type ParamsGetter interface {
	IsIBCClientPaused(ctx sdk.Context, clientID string) bool
}

var _ api.IBCModule = (*IBCMiddleware)(nil)

// IBCMiddleware refuses packets on paused corridors.
type IBCMiddleware struct {
	app    api.IBCModule
	params ParamsGetter
}

// NewIBCMiddleware wraps app so both packet directions honor the pause.
func NewIBCMiddleware(params ParamsGetter, app api.IBCModule) IBCMiddleware {
	return IBCMiddleware{app: app, params: params}
}

// OnSendPacket refuses to originate a transfer on a paused corridor.
//
// Returning an error here fails the sending transaction, so nothing is escrowed
// and the sender keeps their funds.
func (im IBCMiddleware) OnSendPacket(
	ctx sdk.Context,
	sourceClient string,
	destinationClient string,
	sequence uint64,
	payload channeltypesv2.Payload,
	signer sdk.AccAddress,
) error {
	if im.params.IsIBCClientPaused(ctx, sourceClient) {
		return fmt.Errorf("ibc corridor %s is paused by governance", sourceClient)
	}
	return im.app.OnSendPacket(ctx, sourceClient, destinationClient, sequence, payload, signer)
}

// OnRecvPacket rejects an inbound transfer on a paused corridor.
//
// It returns a *failed* recv result rather than an error, which is the important
// choice: a failure acknowledgement travels back to the counterparty and refunds
// its sender. Erroring instead would leave the packet stuck until it timed out,
// holding the sender's funds in escrow on the other chain for the duration.
//
// The destination client is the one checked here — that is this chain's name for
// the corridor, the same id governance pauses.
func (im IBCMiddleware) OnRecvPacket(
	ctx sdk.Context,
	sourceClient string,
	destinationClient string,
	sequence uint64,
	payload channeltypesv2.Payload,
	relayer sdk.AccAddress,
) channeltypesv2.RecvPacketResult {
	if im.params.IsIBCClientPaused(ctx, destinationClient) {
		ctx.EventManager().EmitEvent(sdk.NewEvent(
			EventTypeRecvPaused,
			sdk.NewAttribute(AttributeKeyClientID, destinationClient),
			sdk.NewAttribute(AttributeKeySequence, fmt.Sprint(sequence)),
		))
		return channeltypesv2.RecvPacketResult{Status: channeltypesv2.PacketStatus_Failure}
	}
	return im.app.OnRecvPacket(ctx, sourceClient, destinationClient, sequence, payload, relayer)
}

// OnTimeoutPacket is deliberately not gated.
//
// A timeout refunds a sender whose packet was never delivered. Blocking it while
// paused would strand exactly the funds the pause is meant to protect.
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

// OnAcknowledgementPacket is deliberately not gated, for the same reason as
// timeouts: an acknowledgement settles a transfer that already happened. Refusing
// it would leave in-flight packets unresolved on both sides, which is worse than
// the state the pause was called to stop.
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
