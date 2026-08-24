package integration

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/evm/testutil/integration/base/factory"
	evmfactory "github.com/cosmos/evm/testutil/integration/evm/factory"
	"github.com/cosmos/evm/testutil/integration/evm/grpc"
	"github.com/cosmos/evm/testutil/keyring"
	evmtypes "github.com/cosmos/evm/x/vm/types"
	"github.com/peersyst/cbdc-node/app"
	cbdccommon "github.com/peersyst/cbdc-node/testutil/integration/cbdc/common"
	swaptypes "github.com/peersyst/cbdc-node/x/swap/types"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// foreignDenom stands in for a voucher that arrived from another chain. It is
// funded at genesis on every prefunded account.
const foreignDenom = "uusd"

// exchangeKeyIndex is the keyring account standing in for the central bank's
// exchange multisig.
//
// It has to be a real key, not a derived address: the payout leaves the
// exchange's own balance, so the exchange signs for it. It also has to hold
// inventory of whatever it pays out — nothing is minted any more, so an exchange
// with an empty balance simply cannot settle.
const exchangeKeyIndex = 4

// SwapTestSuite runs on its own network so the foreign denom can be granted at
// genesis without disturbing the shared fixture.
type SwapTestSuite struct {
	suite.Suite

	network     *Network
	keyring     keyring.Keyring
	factory     evmfactory.TxFactory
	exchange    keyring.Key
	exchangeStr string
}

func TestSwapTestSuite(t *testing.T) {
	suite.Run(t, new(SwapTestSuite))
}

func (s *SwapTestSuite) SetupTest() {
	cbdccommon.SetupSdkConfig()

	kr := keyring.New(5)
	s.exchange = kr.GetKey(exchangeKeyIndex)
	s.exchangeStr = s.exchange.AccAddr.String()

	customGenesis := cbdccommon.CustomGenesisState{}
	evmGen := evmtypes.DefaultGenesisState()
	evmGen.Params.EvmDenom = app.BaseDenom
	customGenesis[evmtypes.ModuleName] = evmGen

	// Swapping is disabled until an exchange address is set.
	swapGen := swaptypes.DefaultGenesis()
	swapGen.Params = swaptypes.NewParams(s.exchangeStr)
	customGenesis[swaptypes.ModuleName] = swapGen

	s.network = NewIntegrationNetwork(
		cbdccommon.WithPreFundedAccounts(kr.GetAllAccAddrs()...),
		cbdccommon.WithOtherDenoms([]string{foreignDenom}),
		cbdccommon.WithAmountOfValidators(5),
		cbdccommon.WithCustomGenesis(customGenesis),
		cbdccommon.WithBondDenom("apoa"),
		cbdccommon.WithMaxValidators(7),
		cbdccommon.WithMinDepositAmt(sdkmath.NewInt(1)),
		cbdccommon.WithValidatorOperators(kr.GetAllAccAddrs()),
	)
	s.Require().NotNil(s.network)

	grpcHandler := grpc.NewIntegrationHandler(s.network)
	s.factory = evmfactory.New(s.network, grpcHandler)
	s.keyring = kr
}

func (s *SwapTestSuite) balance(addr sdk.AccAddress, denom string) sdkmath.Int {
	return s.network.BankKeeper().GetBalance(s.network.GetContext(), addr, denom).Amount
}

func (s *SwapTestSuite) supply(denom string) sdkmath.Int {
	return s.network.BankKeeper().GetSupply(s.network.GetContext(), denom).Amount
}

func (s *SwapTestSuite) setPrice(key keyring.Key, from, to, rate string) error {
	msg := swaptypes.NewMsgSetPrice(key.AccAddr.String(), from, to, sdkmath.LegacyMustNewDecFromStr(rate))
	_, err := s.factory.CommitCosmosTx(key.Priv, factory.CosmosTxArgs{Msgs: []sdk.Msg{msg}})
	if err != nil {
		return err
	}
	return s.network.NextBlock()
}

// escrow runs the incoming leg for key.
func (s *SwapTestSuite) escrow(key keyring.Key, from, to string, amount sdkmath.Int) error {
	msg := swaptypes.NewMsgSwap(key.AccAddr.String(), key.AccAddr.String(), from, to, amount)
	_, err := s.factory.CommitCosmosTx(key.Priv, factory.CosmosTxArgs{Msgs: []sdk.Msg{msg}})
	if err != nil {
		return err
	}
	return s.network.NextBlock()
}

// TestExchangeEndToEnd settles both legs and checks that an exchange creates and
// destroys nothing: it only moves balances between the initiator and the
// exchange.
func (s *SwapTestSuite) TestExchangeEndToEnd() {
	key := s.keyring.GetKey(0)

	foreignBefore := s.balance(key.AccAddr, foreignDenom)
	require.True(s.T(), foreignBefore.IsPositive(), "genesis should have funded %s", foreignDenom)

	require.NoError(s.T(), s.setPrice(key, foreignDenom, app.BaseDenom, "0.04"))

	amount := sdkmath.NewInt(1_000_000)
	expectedPayout := sdkmath.LegacyMustNewDecFromStr("0.04").MulInt(amount).TruncateInt()

	hnlSupplyBefore := s.supply(app.BaseDenom)
	foreignSupplyBefore := s.supply(foreignDenom)
	exchangeForeignBefore := s.balance(s.exchange.AccAddr, foreignDenom)
	exchangeHnlBefore := s.balance(s.exchange.AccAddr, app.BaseDenom)
	require.True(s.T(), exchangeHnlBefore.GTE(expectedPayout), "exchange needs inventory to settle")

	// Leg one: the initiator's funds leave for the module account and the swap
	// is recorded as pending.
	require.NoError(s.T(), s.escrow(key, foreignDenom, app.BaseDenom, amount))

	pending, found := s.network.SwapKeeper().GetPendingSwap(s.network.GetContext(), key.AccAddr)
	require.True(s.T(), found, "escrow should leave a pending swap")
	require.Equal(s.T(), amount, pending.Escrowed.Amount)

	// Leg two: the exchange pays out of its own balance and takes the escrow.
	pay := swaptypes.NewMsgPaySwap(s.exchangeStr, key.AccAddr.String())
	_, err := s.factory.CommitCosmosTx(s.exchange.Priv, factory.CosmosTxArgs{Msgs: []sdk.Msg{pay}})
	require.NoError(s.T(), err)
	require.NoError(s.T(), s.network.NextBlock())

	_, found = s.network.SwapKeeper().GetPendingSwap(s.network.GetContext(), key.AccAddr)
	require.False(s.T(), found, "settlement should consume the pending swap")

	// The incoming asset ends up with the exchange.
	require.Equal(s.T(), exchangeForeignBefore.Add(amount), s.balance(s.exchange.AccAddr, foreignDenom))
	require.Equal(s.T(), foreignBefore.Sub(amount), s.balance(key.AccAddr, foreignDenom))

	// Nothing is minted or burned on either side. This is the invariant that
	// separates the inventory model from the old mint-based one.
	require.Equal(s.T(), foreignSupplyBefore, s.supply(foreignDenom), "%s supply must not change", foreignDenom)
	require.Equal(s.T(), hnlSupplyBefore, s.supply(app.BaseDenom), "%s supply must not change", app.BaseDenom)
}

// 🔴 The reason MsgAssertSwapSettled exists.
//
// x/group runs a proposal's messages in a cached context and returns success
// from MsgExec even when the inner message failed, so a settlement transaction
// carrying two MsgExec cannot rely on one leg reverting the other. A failing
// top-level message can. This proves that mechanism directly: an escrow with no
// payout, followed by the assertion, must leave the initiator's balance exactly
// as it was.
func (s *SwapTestSuite) TestUnsettledEscrowRevertsTheTransaction() {
	key := s.keyring.GetKey(1)
	require.NoError(s.T(), s.setPrice(key, foreignDenom, app.BaseDenom, "0.04"))

	before := s.balance(key.AccAddr, foreignDenom)

	swap := swaptypes.NewMsgSwap(
		key.AccAddr.String(), key.AccAddr.String(),
		foreignDenom, app.BaseDenom, sdkmath.NewInt(1_000_000),
	)
	assert := swaptypes.NewMsgAssertSwapSettled(key.AccAddr.String(), key.AccAddr.String())

	_, err := s.factory.CommitCosmosTx(key.Priv, factory.CosmosTxArgs{Msgs: []sdk.Msg{swap, assert}})
	require.Error(s.T(), err, "an escrow with no payout must not commit")
	require.Contains(s.T(), err.Error(), swaptypes.ErrSwapNotSettled.Error())

	require.NoError(s.T(), s.network.NextBlock())
	require.Equal(s.T(), before, s.balance(key.AccAddr, foreignDenom), "balance must be untouched")

	_, found := s.network.SwapKeeper().GetPendingSwap(s.network.GetContext(), key.AccAddr)
	require.False(s.T(), found, "the reverted escrow must leave no pending swap")
}

// The exchange holds real inventory, so it can run dry. The escrow must survive
// so the swap can be retried or cancelled.
func (s *SwapTestSuite) TestPayoutWithoutLiquidityFails() {
	key := s.keyring.GetKey(2)

	// Derived from what the exchange actually holds rather than a large
	// constant: one base unit at this rate is worth exactly one more than the
	// whole inventory, so the test cannot quietly stop exercising the shortfall
	// if genesis funding changes.
	held := s.balance(s.exchange.AccAddr, app.BaseDenom)
	require.NoError(s.T(), s.setPrice(key, foreignDenom, app.BaseDenom, held.AddRaw(1).String()))
	require.NoError(s.T(), s.escrow(key, foreignDenom, app.BaseDenom, sdkmath.NewInt(1)))

	pay := swaptypes.NewMsgPaySwap(s.exchangeStr, key.AccAddr.String())
	_, err := s.factory.CommitCosmosTx(s.exchange.Priv, factory.CosmosTxArgs{Msgs: []sdk.Msg{pay}})
	require.Error(s.T(), err, "payout beyond the exchange's inventory must fail")
	require.Contains(s.T(), err.Error(), swaptypes.ErrExchangeLiquidity.Error())

	require.NoError(s.T(), s.network.NextBlock())
	_, found := s.network.SwapKeeper().GetPendingSwap(s.network.GetContext(), key.AccAddr)
	require.True(s.T(), found, "a failed payout must leave the escrow recoverable")
}

// An escrow that was never paid can be refunded, and the refund comes from the
// module account rather than exchange reserves.
func (s *SwapTestSuite) TestCancelRefundsEscrow() {
	key := s.keyring.GetKey(3)
	require.NoError(s.T(), s.setPrice(key, foreignDenom, app.BaseDenom, "0.04"))

	before := s.balance(key.AccAddr, foreignDenom)
	exchangeBefore := s.balance(s.exchange.AccAddr, foreignDenom)

	amount := sdkmath.NewInt(1_000_000)
	require.NoError(s.T(), s.escrow(key, foreignDenom, app.BaseDenom, amount))
	require.Equal(s.T(), before.Sub(amount), s.balance(key.AccAddr, foreignDenom))

	cancel := swaptypes.NewMsgCancelSwap(key.AccAddr.String())
	_, err := s.factory.CommitCosmosTx(key.Priv, factory.CosmosTxArgs{Msgs: []sdk.Msg{cancel}})
	require.NoError(s.T(), err)
	require.NoError(s.T(), s.network.NextBlock())

	require.Equal(s.T(), before, s.balance(key.AccAddr, foreignDenom), "escrow should be returned in full")
	require.Equal(s.T(), exchangeBefore, s.balance(s.exchange.AccAddr, foreignDenom), "a cancel must not touch the exchange")
}

// Only the configured exchange address may pay out.
func (s *SwapTestSuite) TestPayoutByForeignAccountFails() {
	key := s.keyring.GetKey(0)
	impostor := s.keyring.GetKey(3)

	require.NoError(s.T(), s.setPrice(key, foreignDenom, app.BaseDenom, "0.04"))
	require.NoError(s.T(), s.escrow(key, foreignDenom, app.BaseDenom, sdkmath.NewInt(1_000_000)))

	pay := swaptypes.NewMsgPaySwap(impostor.AccAddr.String(), key.AccAddr.String())
	_, err := s.factory.CommitCosmosTx(impostor.Priv, factory.CosmosTxArgs{Msgs: []sdk.Msg{pay}})
	require.Error(s.T(), err)
	require.Contains(s.T(), err.Error(), swaptypes.ErrUnauthorizedPayer.Error())
}

// A swap with no rate in that direction is refused and nothing moves.
func (s *SwapTestSuite) TestSwapWithoutPriceFails() {
	key := s.keyring.GetKey(1)
	before := s.balance(key.AccAddr, foreignDenom)

	err := s.escrow(key, foreignDenom, app.BaseDenom, sdkmath.ZeroInt())
	require.Error(s.T(), err, "swap without a price should fail")
	require.Contains(s.T(), err.Error(), swaptypes.ErrPriceNotFound.Error())

	require.NoError(s.T(), s.network.NextBlock())
	require.Equal(s.T(), before, s.balance(key.AccAddr, foreignDenom), "balance must be untouched")
}

// One rate per pair: the opposite direction is derived as 1/rate at settlement.
//
// Settles INTO the foreign denom on purpose. Gas is paid in app.BaseDenom and
// dwarfs a payout of this size, so the native balance cannot carry an exact
// assertion — the foreign denom is untouched by fees and can.
func (s *SwapTestSuite) TestSwapDerivesReversePrice() {
	key := s.keyring.GetKey(2)

	// Quoted uusd -> ahnl; the swap is the reverse, ahnl -> uusd, so the rate
	// used is 1/0.04 = 25.
	require.NoError(s.T(), s.setPrice(key, foreignDenom, app.BaseDenom, "0.04"))

	amount := sdkmath.NewInt(1_000)
	foreignBefore := s.balance(key.AccAddr, foreignDenom)
	require.NoError(s.T(), s.escrow(key, app.BaseDenom, foreignDenom, amount))

	pay := swaptypes.NewMsgPaySwap(s.exchangeStr, key.AccAddr.String())
	_, err := s.factory.CommitCosmosTx(s.exchange.Priv, factory.CosmosTxArgs{Msgs: []sdk.Msg{pay}})
	require.NoError(s.T(), err)
	require.NoError(s.T(), s.network.NextBlock())

	// 1/0.04 = 25, so 1000 ahnl settles at exactly 25000 uusd. Asserting the
	// figure is the point: without it the derivation could return anything.
	expected := sdkmath.NewInt(25_000)
	require.Equal(s.T(), foreignBefore.Add(expected), s.balance(key.AccAddr, foreignDenom))
}

// An account cannot swap somebody else's funds.
func (s *SwapTestSuite) TestSwapOtherAccountFails() {
	signer := s.keyring.GetKey(3)
	victim := s.keyring.GetKey(1)
	victimBefore := s.balance(victim.AccAddr, foreignDenom)

	require.NoError(s.T(), s.setPrice(signer, foreignDenom, app.BaseDenom, "0.04"))

	swap := swaptypes.NewMsgSwap(
		signer.AccAddr.String(), victim.AccAddr.String(),
		foreignDenom, app.BaseDenom, sdkmath.ZeroInt(),
	)
	_, err := s.factory.CommitCosmosTx(signer.Priv, factory.CosmosTxArgs{Msgs: []sdk.Msg{swap}})
	require.Error(s.T(), err, "swapping another account must fail")

	require.NoError(s.T(), s.network.NextBlock())
	require.Equal(s.T(), victimBefore, s.balance(victim.AccAddr, foreignDenom), "victim balance must be untouched")
}

// Any pair with a stored rate is exchangeable: the target no longer has to be
// the chain's own denom, because nothing is minted.
func (s *SwapTestSuite) TestExchangeIntoForeignDenom() {
	key := s.keyring.GetKey(0)
	require.NoError(s.T(), s.setPrice(key, app.BaseDenom, foreignDenom, "25"))

	err := s.escrow(key, app.BaseDenom, foreignDenom, sdkmath.NewInt(1_000))
	require.NoError(s.T(), err, "an exchange into a foreign denom should be accepted")

	pending, found := s.network.SwapKeeper().GetPendingSwap(s.network.GetContext(), key.AccAddr)
	require.True(s.T(), found)
	require.Equal(s.T(), foreignDenom, pending.ToDenom)
}
