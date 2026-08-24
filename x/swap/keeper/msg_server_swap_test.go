package keeper

import (
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/peersyst/cbdc-node/testutil/sample"
	"github.com/peersyst/cbdc-node/x/swap/types"
)

// eventAttrs returns the attributes of the first event of the given type.
func eventAttrs(t *testing.T, ctx sdk.Context, eventType string) map[string]string {
	t.Helper()
	for _, ev := range ctx.EventManager().Events() {
		if ev.Type != eventType {
			continue
		}
		attrs := map[string]string{}
		for _, a := range ev.Attributes {
			attrs[a.Key] = a.Value
		}
		return attrs
	}
	t.Fatalf("expected a %s event", eventType)
	return nil
}

func TestMsgServerSwapEscrows(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, escrowHappyPath(balance))
	srv := NewMsgServerImpl(*k)
	addr := sample.AccAddress()
	setRate(k, ctx)

	_, err := srv.Swap(ctx, types.NewMsgSwap(addr, addr, testFromDenom, testToDenom, math.ZeroInt()))
	require.NoError(t, err)

	attrs := eventAttrs(t, ctx, types.EventTypeSwap)
	require.Equal(t, addr, attrs[types.AttributeAddress])
	require.Equal(t, "100"+testFromDenom, attrs[types.AttributeEscrowed])
	// Nothing is paid on this leg — the payout comes from the exchange.
	require.NotContains(t, attrs, types.AttributePaid)
}

// An account can only swap its own funds.
func TestMsgServerSwapRejectsOtherAddress(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, escrowHappyPath(balance))
	srv := NewMsgServerImpl(*k)
	setRate(k, ctx)

	msg := types.NewMsgSwap(sample.AccAddress(), sample.AccAddress(), testFromDenom, testToDenom, math.ZeroInt())
	_, err := srv.Swap(ctx, msg)
	require.ErrorIs(t, err, types.ErrUnauthorized)
}

func TestMsgServerSwapNoPrice(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, escrowHappyPath(balance))
	srv := NewMsgServerImpl(*k)
	addr := sample.AccAddress()

	_, err := srv.Swap(ctx, types.NewMsgSwap(addr, addr, testFromDenom, testToDenom, math.ZeroInt()))
	require.ErrorIs(t, err, types.ErrPriceNotFound)
}

func TestMsgServerPaySwap(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, payoutMocks(balance, sdk.NewCoin(testToDenom, math.NewInt(1000))))
	srv := NewMsgServerImpl(*k)
	addr := sample.AccAddress()
	setRate(k, ctx)

	_, err := srv.Swap(ctx, types.NewMsgSwap(addr, addr, testFromDenom, testToDenom, math.ZeroInt()))
	require.NoError(t, err)

	_, err = srv.PaySwap(ctx, types.NewMsgPaySwap(testExchangeAddress.String(), addr))
	require.NoError(t, err)

	attrs := eventAttrs(t, ctx, types.EventTypePaySwap)
	require.Equal(t, addr, attrs[types.AttributeAddress])
	require.Equal(t, "100"+testFromDenom, attrs[types.AttributeEscrowed])
	require.Equal(t, "4"+testToDenom, attrs[types.AttributePaid])
}

// ---------------------------------------------------------------------------
// The settlement assertion
// ---------------------------------------------------------------------------

// x/group reports success from MsgExec even when the inner message failed, so a
// settlement transaction cannot rely on one leg reverting the other. The assert
// is what turns an unpaid escrow into a transaction-level error.
func TestMsgServerAssertSwapSettledFailsWhilePending(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, escrowHappyPath(balance))
	srv := NewMsgServerImpl(*k)
	addr := sample.AccAddress()
	setRate(k, ctx)

	_, err := srv.Swap(ctx, types.NewMsgSwap(addr, addr, testFromDenom, testToDenom, math.ZeroInt()))
	require.NoError(t, err)

	_, err = srv.AssertSwapSettled(ctx, types.NewMsgAssertSwapSettled(addr, addr))
	require.ErrorIs(t, err, types.ErrSwapNotSettled)
}

func TestMsgServerAssertSwapSettledPassesOncePaid(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, payoutMocks(balance, sdk.NewCoin(testToDenom, math.NewInt(1000))))
	srv := NewMsgServerImpl(*k)
	addr := sample.AccAddress()
	setRate(k, ctx)

	_, err := srv.Swap(ctx, types.NewMsgSwap(addr, addr, testFromDenom, testToDenom, math.ZeroInt()))
	require.NoError(t, err)
	_, err = srv.PaySwap(ctx, types.NewMsgPaySwap(testExchangeAddress.String(), addr))
	require.NoError(t, err)

	_, err = srv.AssertSwapSettled(ctx, types.NewMsgAssertSwapSettled(addr, addr))
	require.NoError(t, err)
}

// An address that never swapped has nothing outstanding.
func TestMsgServerAssertSwapSettledPassesWhenNoSwap(t *testing.T) {
	k, ctx, _ := swapKeeperTestSetup(t, nil)
	srv := NewMsgServerImpl(*k)
	addr := sample.AccAddress()

	_, err := srv.AssertSwapSettled(ctx, types.NewMsgAssertSwapSettled(addr, addr))
	require.NoError(t, err)
}

func TestMsgServerCancelSwapRefunds(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, escrowHappyPath(balance))
	srv := NewMsgServerImpl(*k)
	addr := sample.AccAddress()
	setRate(k, ctx)

	_, err := srv.Swap(ctx, types.NewMsgSwap(addr, addr, testFromDenom, testToDenom, math.ZeroInt()))
	require.NoError(t, err)

	_, err = srv.CancelSwap(ctx, types.NewMsgCancelSwap(addr))
	require.NoError(t, err)

	attrs := eventAttrs(t, ctx, types.EventTypeCancelSwap)
	require.Equal(t, "100"+testFromDenom, attrs[types.AttributeEscrowed])
}
