package keeper

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/peersyst/cbdc-node/testutil/sample"
	"github.com/peersyst/cbdc-node/x/swap/types"
)

func testAddr(t *testing.T) sdk.AccAddress {
	t.Helper()
	addr, err := sdk.AccAddressFromBech32(sample.AccAddress())
	require.NoError(t, err)
	return addr
}

var testRate = math.LegacyMustNewDecFromStr("0.04")

// setRate stores the rate for the pair the tests exchange over.
func setRate(k *Keeper, ctx sdk.Context) {
	k.SetPrice(ctx, types.NewPrice(testFromDenom, testToDenom, testRate))
}

// ---------------------------------------------------------------------------
// Escrow leg
// ---------------------------------------------------------------------------

func TestEscrowSwapWholeBalance(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, m := swapKeeperTestSetup(t, escrowGatingMocks(balance))
	addr := testAddr(t)
	setRate(k, ctx)

	// Escrow goes to the module account, not to the exchange: an unpaid swap has
	// to be refundable without touching exchange reserves.
	m.bank.EXPECT().
		SendCoinsFromAccountToModule(gomock.Any(), addr, types.ModuleName, sdk.NewCoins(balance)).
		Return(nil)

	escrowed, err := k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.ZeroInt())
	require.NoError(t, err)
	require.Equal(t, balance, escrowed)

	pending, found := k.GetPendingSwap(ctx, addr)
	require.True(t, found)
	require.Equal(t, balance, pending.Escrowed)
	require.Equal(t, testToDenom, pending.ToDenom)
}

func TestEscrowSwapPartialAmount(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, m := swapKeeperTestSetup(t, escrowGatingMocks(balance))
	addr := testAddr(t)
	setRate(k, ctx)

	part := sdk.NewCoin(testFromDenom, math.NewInt(30))
	m.bank.EXPECT().
		SendCoinsFromAccountToModule(gomock.Any(), addr, types.ModuleName, sdk.NewCoins(part)).
		Return(nil)

	escrowed, err := k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.NewInt(30))
	require.NoError(t, err)
	require.Equal(t, part, escrowed)
}

func TestEscrowSwapAmountExceedsBalance(t *testing.T) {
	k, ctx, _ := swapKeeperTestSetup(t, escrowGatingMocks(sdk.NewCoin(testFromDenom, math.NewInt(100))))
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, testAddr(t), testFromDenom, testToDenom, math.NewInt(101))
	require.ErrorIs(t, err, types.ErrInsufficientAmount)
}

func TestEscrowSwapNoPrice(t *testing.T) {
	k, ctx, _ := swapKeeperTestSetup(t, escrowHappyPath(sdk.NewCoin(testFromDenom, math.NewInt(100))))

	_, err := k.EscrowSwap(ctx, testAddr(t), testFromDenom, testToDenom, math.ZeroInt())
	require.ErrorIs(t, err, types.ErrPriceNotFound)
}

// Only one direction of a pair is stored; the other is derived from it, so a
// reverse-only rate still makes the swap quotable.
func TestEscrowSwapDerivesReversePrice(t *testing.T) {
	k, ctx, _ := swapKeeperTestSetup(t, escrowHappyPath(sdk.NewCoin(testFromDenom, math.NewInt(100))))
	k.SetPrice(ctx, types.NewPrice(testToDenom, testFromDenom, math.LegacyMustNewDecFromStr("25")))

	_, err := k.EscrowSwap(ctx, testAddr(t), testFromDenom, testToDenom, math.ZeroInt())
	require.NoError(t, err)
}

// With neither direction stored there is nothing to derive from.
func TestGetEffectivePriceWithoutEitherDirection(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)

	_, err := k.GetEffectivePrice(ctx, testFromDenom, testToDenom)
	require.ErrorIs(t, err, types.ErrPriceNotFound)
}

// A stored direction is used as-is; the reverse is 1/rate.
func TestGetEffectivePriceInverts(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	k.SetPrice(ctx, types.NewPrice(testFromDenom, testToDenom, math.LegacyMustNewDecFromStr("2.5")))

	direct, err := k.GetEffectivePrice(ctx, testFromDenom, testToDenom)
	require.NoError(t, err)
	require.True(t, math.LegacyMustNewDecFromStr("2.5").Equal(direct.Price))

	inverse, err := k.GetEffectivePrice(ctx, testToDenom, testFromDenom)
	require.NoError(t, err)
	require.True(t, math.LegacyMustNewDecFromStr("0.4").Equal(inverse.Price), "got %s", inverse.Price)
}

// An explicitly stored reverse wins over the derived one, so a pair can still
// be quoted asymmetrically by writing both directions.
func TestGetEffectivePricePrefersStoredDirection(t *testing.T) {
	k, ctx := priceOnlyKeeper(t)
	k.SetPrice(ctx, types.NewPrice(testFromDenom, testToDenom, math.LegacyMustNewDecFromStr("2.5")))
	k.SetPrice(ctx, types.NewPrice(testToDenom, testFromDenom, math.LegacyMustNewDecFromStr("0.3")))

	inverse, err := k.GetEffectivePrice(ctx, testToDenom, testFromDenom)
	require.NoError(t, err)
	require.True(t, math.LegacyMustNewDecFromStr("0.3").Equal(inverse.Price), "stored rate must win over 1/rate")
}

// Any pair with a stored rate is exchangeable now that nothing is minted; the
// target no longer has to be the chain's own denom.
func TestEscrowSwapAllowsForeignToDenom(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, escrowHappyPath(balance))
	k.SetPrice(ctx, types.NewPrice(testFromDenom, "ueur", math.LegacyMustNewDecFromStr("0.9")))

	escrowed, err := k.EscrowSwap(ctx, testAddr(t), testFromDenom, "ueur", math.ZeroInt())
	require.NoError(t, err)
	require.Equal(t, balance, escrowed)
}

func TestEscrowSwapZeroBalance(t *testing.T) {
	k, ctx, _ := swapKeeperTestSetup(t, escrowGatingMocks(sdk.NewCoin(testFromDenom, math.ZeroInt())))
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, testAddr(t), testFromDenom, testToDenom, math.ZeroInt())
	require.ErrorIs(t, err, types.ErrZeroBalance)
}

func TestEscrowSwapBlockedAddr(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, func(ctx sdk.Context, m swapMocks) {
		m.bank.EXPECT().BlockedAddr(gomock.Any()).Return(true).AnyTimes()
		m.bank.EXPECT().GetBalance(gomock.Any(), gomock.Any(), gomock.Any()).Return(balance).AnyTimes()
	})
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, testAddr(t), testFromDenom, testToDenom, math.ZeroInt())
	require.ErrorIs(t, err, types.ErrBlockedAddr)
}

// Until governance names an exchange address there is no counterparty, so an
// exchange cannot be started at all.
func TestEscrowSwapRejectsUnsetExchangeAddress(t *testing.T) {
	k, ctx, _ := swapKeeperTestSetup(t, escrowGatingMocks(sdk.NewCoin(testFromDenom, math.NewInt(100))))
	k.SetParams(ctx, types.DefaultParams())
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, testAddr(t), testFromDenom, testToDenom, math.ZeroInt())
	require.ErrorIs(t, err, types.ErrExchangeAddressUnset)
}

// The exchange is the counterparty to every swap; swapping with itself would
// move nothing while still writing pending state.
func TestEscrowSwapRejectsExchangeAsInitiator(t *testing.T) {
	k, ctx, _ := swapKeeperTestSetup(t, escrowGatingMocks(sdk.NewCoin(testFromDenom, math.NewInt(100))))
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, testExchangeAddress, testFromDenom, testToDenom, math.ZeroInt())
	require.ErrorIs(t, err, types.ErrSwapWithExchange)
}

func TestEscrowSwapRejectsSecondPending(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, escrowHappyPath(balance))
	addr := testAddr(t)
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.NewInt(10))
	require.NoError(t, err)

	_, err = k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.NewInt(10))
	require.ErrorIs(t, err, types.ErrPendingSwapExists)
}

// ---------------------------------------------------------------------------
// Payout leg
// ---------------------------------------------------------------------------

func TestPaySwapSettles(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	held := sdk.NewCoin(testToDenom, math.NewInt(1000))
	k, ctx, m := swapKeeperTestSetup(t, payoutGatingMocks(balance, held))
	addr := testAddr(t)
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.ZeroInt())
	require.NoError(t, err)

	// 100 * 0.04 = 4 paid out of the exchange's own balance; the escrow then
	// moves from the module account to the exchange.
	paidCoin := sdk.NewCoin(testToDenom, math.NewInt(4))
	m.bank.EXPECT().SendCoins(gomock.Any(), testExchangeAddress, addr, sdk.NewCoins(paidCoin)).Return(nil)
	m.bank.EXPECT().
		SendCoinsFromModuleToAccount(gomock.Any(), types.ModuleName, testExchangeAddress, sdk.NewCoins(balance)).
		Return(nil)

	escrowed, paid, err := k.PaySwap(ctx, testExchangeAddress, addr)
	require.NoError(t, err)
	require.Equal(t, balance, escrowed)
	require.Equal(t, paidCoin, paid)

	_, found := k.GetPendingSwap(ctx, addr)
	require.False(t, found, "pending entry must be consumed")
}

func TestPaySwapTruncates(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(101))
	k, ctx, _ := swapKeeperTestSetup(t, payoutMocks(balance, sdk.NewCoin(testToDenom, math.NewInt(1000))))
	addr := testAddr(t)
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.ZeroInt())
	require.NoError(t, err)

	_, paid, err := k.PaySwap(ctx, testExchangeAddress, addr)
	require.NoError(t, err)
	// 101 * 0.04 = 4.04, truncated to 4 — the exchange never overpays.
	require.Equal(t, math.NewInt(4), paid.Amount)
}

// The rate is read when the exchange settles, not when the swap was escrowed.
func TestPaySwapUsesRateAtSettlement(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, payoutMocks(balance, sdk.NewCoin(testToDenom, math.NewInt(1000))))
	addr := testAddr(t)
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.ZeroInt())
	require.NoError(t, err)

	k.SetPrice(ctx, types.NewPrice(testFromDenom, testToDenom, math.LegacyMustNewDecFromStr("0.08")))

	_, paid, err := k.PaySwap(ctx, testExchangeAddress, addr)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(8), paid.Amount)
}

// Only the configured exchange address may pay out — the payout leaves its
// balance, so nothing else can authorise it.
func TestPaySwapRejectsForeignPayer(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, payoutMocks(balance, sdk.NewCoin(testToDenom, math.NewInt(1000))))
	addr := testAddr(t)
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.ZeroInt())
	require.NoError(t, err)

	_, _, err = k.PaySwap(ctx, testAddr(t), addr)
	require.ErrorIs(t, err, types.ErrUnauthorizedPayer)
}

// The exchange holds real inventory, so running dry is a genuine failure and the
// pending entry must survive for a retry or a cancel.
func TestPaySwapInsufficientLiquidity(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, _ := swapKeeperTestSetup(t, payoutMocks(balance, sdk.NewCoin(testToDenom, math.NewInt(3))))
	addr := testAddr(t)
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.ZeroInt())
	require.NoError(t, err)

	_, _, err = k.PaySwap(ctx, testExchangeAddress, addr)
	require.ErrorIs(t, err, types.ErrExchangeLiquidity)

	_, found := k.GetPendingSwap(ctx, addr)
	require.True(t, found, "a failed payout must leave the escrow recoverable")
}

func TestPaySwapWithoutPending(t *testing.T) {
	k, ctx, _ := swapKeeperTestSetup(t, payoutMocks(sdk.NewCoin(testFromDenom, math.NewInt(100)), sdk.NewCoin(testToDenom, math.NewInt(1000))))

	_, _, err := k.PaySwap(ctx, testExchangeAddress, testAddr(t))
	require.ErrorIs(t, err, types.ErrNoPendingSwap)
}

// A rate too small to pay one base unit is refused rather than settling for
// nothing.
func TestPaySwapDustAmount(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(10))
	k, ctx, _ := swapKeeperTestSetup(t, payoutMocks(balance, sdk.NewCoin(testToDenom, math.NewInt(1000))))
	addr := testAddr(t)
	setRate(k, ctx)

	_, err := k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.ZeroInt())
	require.NoError(t, err)

	// 10 * 0.04 = 0.4, truncates to 0
	_, _, err = k.PaySwap(ctx, testExchangeAddress, addr)
	require.ErrorIs(t, err, types.ErrDustAmount)
}

// ---------------------------------------------------------------------------
// Cancel
// ---------------------------------------------------------------------------

func TestCancelSwapRefundsFromModuleAccount(t *testing.T) {
	balance := sdk.NewCoin(testFromDenom, math.NewInt(100))
	k, ctx, m := swapKeeperTestSetup(t, escrowGatingMocks(balance))
	addr := testAddr(t)
	setRate(k, ctx)

	m.bank.EXPECT().
		SendCoinsFromAccountToModule(gomock.Any(), addr, types.ModuleName, sdk.NewCoins(balance)).
		Return(nil)
	// The refund comes from the module account, never from exchange reserves.
	m.bank.EXPECT().
		SendCoinsFromModuleToAccount(gomock.Any(), types.ModuleName, addr, sdk.NewCoins(balance)).
		Return(nil)

	_, err := k.EscrowSwap(ctx, addr, testFromDenom, testToDenom, math.ZeroInt())
	require.NoError(t, err)

	refunded, err := k.CancelSwap(ctx, addr)
	require.NoError(t, err)
	require.Equal(t, balance, refunded)

	_, found := k.GetPendingSwap(ctx, addr)
	require.False(t, found)
}

func TestCancelSwapWithoutPending(t *testing.T) {
	k, ctx, _ := swapKeeperTestSetup(t, nil)

	_, err := k.CancelSwap(ctx, testAddr(t))
	require.ErrorIs(t, err, types.ErrNoPendingSwap)
}
