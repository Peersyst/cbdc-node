package keeper

import (
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/golang/mock/gomock"

	"github.com/cosmos/cosmos-sdk/runtime"
	sdktestutil "github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	moduletestutil "github.com/cosmos/cosmos-sdk/types/module/testutil"

	"github.com/peersyst/cbdc-node/x/swap/testutil"
	"github.com/peersyst/cbdc-node/x/swap/types"
)

const (
	accountAddressPrefix = "ethm"
	// testToDenom is what an exchange pays out. Nothing is minted, so it is an
	// ordinary denom the exchange address is expected to hold.
	testToDenom   = "mhnl"
	testFromDenom = "uusd"
)

// testExchangeAddress is the counterparty to every swap: it receives the
// incoming asset and pays the outgoing one out of its own balance. Derived
// rather than literal so it stays valid under the prefix set in setupSdkConfig.
var testExchangeAddress = sdk.AccAddress([]byte("swap-exchange-addr__"))

// testAuthority stands in for the gov module account.
var testAuthority = sdk.AccAddress([]byte("swap-authority-addr_"))

func setupSdkConfig() {
	config := sdk.GetConfig()
	config.SetBech32PrefixForAccount(accountAddressPrefix, accountAddressPrefix+"pub")
}

type swapMocks struct {
	bank *testutil.MockBankKeeper
}

// swapKeeperTestSetup returns a keeper backed by a real in-memory store with the
// bank dependency mocked. setExpectations may be nil for tests that never reach
// the bank keeper.
func swapKeeperTestSetup(t *testing.T, setExpectations func(ctx sdk.Context, m swapMocks)) (*Keeper, sdk.Context, swapMocks) {
	setupSdkConfig()

	key := storetypes.NewKVStoreKey(types.StoreKey)
	tsKey := storetypes.NewTransientStoreKey("transient_test")

	testCtx := sdktestutil.DefaultContextWithDB(t, key, tsKey)
	ctx := testCtx.Ctx.WithBlockHeader(tmproto.Header{Time: time.Now()})

	ctrl := gomock.NewController(t)
	m := swapMocks{bank: testutil.NewMockBankKeeper(ctrl)}
	if setExpectations != nil {
		setExpectations(ctx, m)
	}

	encCfg := moduletestutil.MakeTestEncodingConfig()
	types.RegisterInterfaces(encCfg.InterfaceRegistry)

	k := NewKeeper(encCfg.Codec, runtime.NewKVStoreService(key), m.bank, testAuthority.String())
	// Swapping is disabled until an exchange address is set, so every setup
	// configures one; the tests that care about it unset or override it.
	k.SetParams(ctx, types.NewParams(testExchangeAddress.String()))
	return k, ctx, m
}

// priceOnlyKeeper is for tests that never perform a swap.
func priceOnlyKeeper(t *testing.T) (*Keeper, sdk.Context) {
	k, ctx, _ := swapKeeperTestSetup(t, nil)
	return k, ctx
}

// escrowGatingMocks satisfies every pre-flight check on the escrow leg for an
// account holding `balance`, without expecting the transfer itself. Tests that
// assert on exact amounts add those expectations so they are not shadowed by a
// permissive AnyTimes.
func escrowGatingMocks(balance sdk.Coin) func(ctx sdk.Context, m swapMocks) {
	return func(ctx sdk.Context, m swapMocks) {
		m.bank.EXPECT().BlockedAddr(gomock.Any()).Return(false).AnyTimes()
		m.bank.EXPECT().IsSendEnabledCoin(gomock.Any(), gomock.Any()).Return(true).AnyTimes()
		m.bank.EXPECT().GetBalance(gomock.Any(), gomock.Any(), gomock.Any()).Return(balance).AnyTimes()
	}
}

// escrowHappyPath additionally lets the escrow transfer and its refund through
// unchecked. Tests asserting on exact amounts use escrowGatingMocks and set
// their own expectations instead, so a permissive AnyTimes cannot shadow them.
func escrowHappyPath(balance sdk.Coin) func(ctx sdk.Context, m swapMocks) {
	gating := escrowGatingMocks(balance)
	return func(ctx sdk.Context, m swapMocks) {
		gating(ctx, m)
		m.bank.EXPECT().
			SendCoinsFromAccountToModule(gomock.Any(), gomock.Any(), types.ModuleName, gomock.Any()).
			Return(nil).AnyTimes()
		m.bank.EXPECT().
			SendCoinsFromModuleToAccount(gomock.Any(), types.ModuleName, gomock.Any(), gomock.Any()).
			Return(nil).AnyTimes()
	}
}

// payoutGatingMocks covers everything a payout needs EXCEPT the two payout
// transfers, so a test can assert on their exact arguments. A permissive
// AnyTimes() on those would be matched first and the explicit expectation would
// never fire — which looks like a pass while asserting nothing.
func payoutGatingMocks(escrowBalance, held sdk.Coin) func(ctx sdk.Context, m swapMocks) {
	return func(ctx sdk.Context, m swapMocks) {
		m.bank.EXPECT().BlockedAddr(gomock.Any()).Return(false).AnyTimes()
		m.bank.EXPECT().IsSendEnabledCoin(gomock.Any(), gomock.Any()).Return(true).AnyTimes()
		m.bank.EXPECT().
			GetBalance(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ any, _ sdk.AccAddress, denom string) sdk.Coin {
				if denom == held.Denom {
					return held
				}
				return escrowBalance
			}).AnyTimes()
		m.bank.EXPECT().
			SendCoinsFromAccountToModule(gomock.Any(), gomock.Any(), types.ModuleName, gomock.Any()).
			Return(nil).AnyTimes()
	}
}

// payoutMocks covers the payout leg: the exchange is solvent and both transfers
// succeed. `held` is what the exchange holds of the denom being paid out.
func payoutMocks(escrowBalance, held sdk.Coin) func(ctx sdk.Context, m swapMocks) {
	return func(ctx sdk.Context, m swapMocks) {
		m.bank.EXPECT().BlockedAddr(gomock.Any()).Return(false).AnyTimes()
		m.bank.EXPECT().IsSendEnabledCoin(gomock.Any(), gomock.Any()).Return(true).AnyTimes()
		// The escrow leg reads the initiator's balance, the payout leg reads the
		// exchange's; they are told apart by the denom asked for.
		m.bank.EXPECT().
			GetBalance(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ any, _ sdk.AccAddress, denom string) sdk.Coin {
				if denom == held.Denom {
					return held
				}
				return escrowBalance
			}).AnyTimes()
		m.bank.EXPECT().
			SendCoinsFromAccountToModule(gomock.Any(), gomock.Any(), types.ModuleName, gomock.Any()).
			Return(nil).AnyTimes()
		m.bank.EXPECT().SendCoins(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
		m.bank.EXPECT().
			SendCoinsFromModuleToAccount(gomock.Any(), types.ModuleName, gomock.Any(), gomock.Any()).
			Return(nil).AnyTimes()
	}
}
