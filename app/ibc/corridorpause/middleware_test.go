package corridorpause_test

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	"github.com/peersyst/cbdc-node/app/ibc/corridorpause"
)

// pausedSet answers the one question the middleware asks.
type pausedSet map[string]bool

func (p pausedSet) IsIBCClientPaused(_ sdk.Context, clientID string) bool { return p[clientID] }

// spyApp records which callbacks reached the wrapped application.
type spyApp struct {
	sent, recvd, timedOut, acked bool
}

func (s *spyApp) OnSendPacket(sdk.Context, string, string, uint64, channeltypesv2.Payload, sdk.AccAddress) error {
	s.sent = true
	return nil
}

func (s *spyApp) OnRecvPacket(sdk.Context, string, string, uint64, channeltypesv2.Payload, sdk.AccAddress) channeltypesv2.RecvPacketResult {
	s.recvd = true
	return channeltypesv2.RecvPacketResult{Status: channeltypesv2.PacketStatus_Success}
}

func (s *spyApp) OnTimeoutPacket(sdk.Context, string, string, uint64, channeltypesv2.Payload, sdk.AccAddress) error {
	s.timedOut = true
	return nil
}

func (s *spyApp) OnAcknowledgementPacket(sdk.Context, string, string, uint64, []byte, channeltypesv2.Payload, sdk.AccAddress) error {
	s.acked = true
	return nil
}

func newCtx() sdk.Context {
	return sdk.Context{}.WithEventManager(sdk.NewEventManager())
}

const (
	paused = "qbft-0"
	open   = "qbft-1"
)

func TestSendIsRefusedOnAPausedCorridor(t *testing.T) {
	app := &spyApp{}
	mw := corridorpause.NewIBCMiddleware(pausedSet{paused: true}, app)
	ctx := newCtx()

	err := mw.OnSendPacket(ctx, paused, "07-tendermint-0", 1, channeltypesv2.Payload{}, nil)
	if err == nil {
		t.Fatal("a send on a paused corridor must fail")
	}
	if app.sent {
		t.Error("the packet must not reach the transfer stack — nothing may be escrowed")
	}

	// Deliberately no event: baseapp discards everything a failed message
	// emitted (only ante events survive), so a send-side emission could never
	// be observed on chain. x/cbdc's cbdc_corridor_pause is the real signal.
	if got := ctx.EventManager().Events(); len(got) != 0 {
		t.Errorf("a refused send must emit nothing -- %d event(s) would be silently dropped on chain", len(got))
	}
}

// Pausing one corridor must not touch the others. At N countries a blanket pause
// is an outage rather than an incident response.
func TestOtherCorridorsAreUnaffected(t *testing.T) {
	app := &spyApp{}
	mw := corridorpause.NewIBCMiddleware(pausedSet{paused: true}, app)

	if err := mw.OnSendPacket(newCtx(), open, "07-tendermint-0", 1, channeltypesv2.Payload{}, nil); err != nil {
		t.Fatalf("an unpaused corridor must still send: %v", err)
	}
	if !app.sent {
		t.Error("the packet should have reached the transfer stack")
	}
}

// A blocked receive must produce a failure acknowledgement, not an error. The
// acknowledgement travels back and refunds the counterparty's sender; an error
// would leave the packet stuck until timeout with their funds escrowed.
func TestRecvIsRejectedWithAFailureAck(t *testing.T) {
	app := &spyApp{}
	mw := corridorpause.NewIBCMiddleware(pausedSet{paused: true}, app)
	ctx := newCtx()

	res := mw.OnRecvPacket(ctx, "07-tendermint-0", paused, 1, channeltypesv2.Payload{}, nil)
	if res.Status != channeltypesv2.PacketStatus_Failure {
		t.Errorf("status = %v, want Failure", res.Status)
	}
	if app.recvd {
		t.Error("the packet must not reach the transfer stack — no voucher may be minted")
	}
	// The event is the operator's per-packet pause signal. ibc-go re-emits it
	// with every name prefixed "ibccallbackerror-" because the recv failed;
	// what we assert here are the unprefixed originals.
	events := ctx.EventManager().Events()
	if len(events) != 1 {
		t.Fatalf("expected exactly one event, got %d", len(events))
	}
	ev := events[0]
	if ev.Type != corridorpause.EventTypeRecvPaused {
		t.Errorf("event type = %q, want %q", ev.Type, corridorpause.EventTypeRecvPaused)
	}
	attrs := map[string]string{}
	for _, a := range ev.Attributes {
		attrs[a.Key] = a.Value
	}
	if attrs[corridorpause.AttributeKeyClientID] != paused {
		t.Errorf("client_id = %q, want %q", attrs[corridorpause.AttributeKeyClientID], paused)
	}
	if attrs[corridorpause.AttributeKeySequence] != "1" {
		t.Errorf("sequence = %q, want \"1\"", attrs[corridorpause.AttributeKeySequence])
	}
}

// The receive side is keyed on the destination client, which is this chain's name
// for the corridor and the id governance pauses. Checking the source id instead
// would silently fail to pause anything.
func TestRecvChecksTheDestinationClient(t *testing.T) {
	app := &spyApp{}
	mw := corridorpause.NewIBCMiddleware(pausedSet{paused: true}, app)

	// paused id appears as the SOURCE here; this chain's client is open.
	res := mw.OnRecvPacket(newCtx(), paused, open, 1, channeltypesv2.Payload{}, nil)
	if res.Status != channeltypesv2.PacketStatus_Success {
		t.Error("a corridor this chain has not paused must still receive")
	}
	if !app.recvd {
		t.Error("the packet should have reached the transfer stack")
	}
}

// Timeouts and acknowledgements settle transfers that already happened. Blocking
// them during a pause would strand exactly the funds the pause protects.
func TestTimeoutAndAckAreNeverBlocked(t *testing.T) {
	app := &spyApp{}
	mw := corridorpause.NewIBCMiddleware(pausedSet{paused: true}, app)

	if err := mw.OnTimeoutPacket(newCtx(), paused, paused, 1, channeltypesv2.Payload{}, nil); err != nil {
		t.Errorf("a timeout must not be blocked by a pause: %v", err)
	}
	if !app.timedOut {
		t.Error("the timeout must reach the transfer stack so the sender is refunded")
	}

	if err := mw.OnAcknowledgementPacket(newCtx(), paused, paused, 1, nil, channeltypesv2.Payload{}, nil); err != nil {
		t.Errorf("an acknowledgement must not be blocked by a pause: %v", err)
	}
	if !app.acked {
		t.Error("the acknowledgement must reach the transfer stack so the transfer settles")
	}
}

func TestNothingIsPausedByDefault(t *testing.T) {
	app := &spyApp{}
	mw := corridorpause.NewIBCMiddleware(pausedSet{}, app)

	if err := mw.OnSendPacket(newCtx(), paused, open, 1, channeltypesv2.Payload{}, nil); err != nil {
		t.Errorf("an empty pause list must pause nothing: %v", err)
	}
	if res := mw.OnRecvPacket(newCtx(), open, paused, 1, channeltypesv2.Payload{}, nil); res.Status != channeltypesv2.PacketStatus_Success {
		t.Error("an empty pause list must not block receives")
	}
}
