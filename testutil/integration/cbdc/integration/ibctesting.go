package cbdcintegration

import (
	"math/big"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/evm/testutil/keyring"
	feemarkettypes "github.com/cosmos/evm/x/feemarket/types"
	evmtypes "github.com/cosmos/evm/x/vm/types"
	ibctesting "github.com/cosmos/ibc-go/v10/testing"
	"github.com/peersyst/cbdc-node/app"
	cbdccommon "github.com/peersyst/cbdc-node/testutil/integration/cbdc/common"
)

const (
	// AccountsPerIBCChain is the number of pre-funded, signable accounts each IBC
	// test chain is created with.
	AccountsPerIBCChain = 3
	// IBCBondDenom is the staking denom used by the IBC test chains, matching the
	// one the rest of the integration suite uses.
	IBCBondDenom = "apoa"
)

// NewIBCTestChain builds a fully initialized ibctesting.TestChain backed by a
// cbdc-node app, and registers it on the coordinator.
//
// ibctesting's own constructors (NewTestChain / NewCustomAppTestChain) cannot
// build this app: their setupWithGenesisValSet rebuilds the bank genesis with an
// empty metadata list, and x/vm's InitGenesis panics with "denom metadata acbdc
// could not be found". We therefore let the integration harness build the
// genesis -- which sets denom metadata, bond denom and EVM params correctly --
// and then populate the TestChain fields that GetIBCChain leaves unset
// (SenderAccounts, ProposedHeader, TrustedValidators).
//
// The returned chain is driven by ibctesting from here on; do not mix in the
// IntegrationNetwork's own NextBlock helpers, as the two track block time
// separately.
func NewIBCTestChain(
	t *testing.T,
	coord *ibctesting.Coordinator,
	chainID string,
	eip155ChainID *big.Int,
	opts ...cbdccommon.ConfigOption,
) (*ibctesting.TestChain, keyring.Keyring) {
	t.Helper()

	kr := keyring.New(AccountsPerIBCChain)

	// The default EVM genesis denom is the upstream example chain's (aatom); x/vm
	// panics at InitGenesis unless it matches a denom with bank metadata.
	evmGen := evmtypes.DefaultGenesisState()
	evmGen.Params.EvmDenom = app.BaseDenom

	// ibctesting signs with zero fees, so the fee market must not demand a base fee.
	feemarketGen := feemarkettypes.DefaultGenesisState()
	feemarketGen.Params.NoBaseFee = true
	feemarketGen.Params.BaseFee = sdkmath.LegacyZeroDec()
	feemarketGen.Params.MinGasPrice = sdkmath.LegacyZeroDec()

	defaults := []cbdccommon.ConfigOption{
		cbdccommon.WithChainID(chainID, eip155ChainID),
		cbdccommon.WithPreFundedAccounts(kr.GetAllAccAddrs()...),
		cbdccommon.WithBondDenom(IBCBondDenom),
		cbdccommon.WithMaxValidators(7),
		cbdccommon.WithMinDepositAmt(sdkmath.NewInt(1)),
		cbdccommon.WithCustomGenesis(cbdccommon.CustomGenesisState{
			evmtypes.ModuleName:       evmGen,
			feemarkettypes.ModuleName: feemarketGen,
		}),
	}

	network := New(append(defaults, opts...)...)
	chain := network.GetIBCChain(t, coord)
	chain.TrustedValidators = make(map[uint64]*cmttypes.ValidatorSet)

	// Populate the sender accounts ibctesting needs to sign and deliver txs.
	// GetIBCChain deliberately leaves these empty.
	ctx := network.GetContext()
	for i, addr := range kr.GetAllAccAddrs() {
		acc := network.app.AccountKeeper.GetAccount(ctx, addr)
		if acc == nil {
			t.Fatalf("pre-funded account %s missing from state on %s", addr, chainID)
		}
		chain.SenderAccounts = append(chain.SenderAccounts, ibctesting.SenderAccount{
			SenderAccount: acc,
			SenderPrivKey: kr.GetPrivKey(i),
		})
	}
	chain.SenderAccount = chain.SenderAccounts[0].SenderAccount
	chain.SenderPrivKey = chain.SenderAccounts[0].SenderPrivKey

	coord.Chains[chainID] = chain
	return chain, kr
}

// NewIBCCoordinator stands up n cbdc-node chains wired to a single ibctesting
// Coordinator, ready for IBC v1 or v2 path setup.
//
// The coordinator clock is aligned to the chains' genesis time (the harness
// inits at time.Now(), while ibctesting's default epoch is in the past); without
// this, the first ibctesting block would move time backwards and light client
// creation would fail.
func NewIBCCoordinator(t *testing.T, n int) (*ibctesting.Coordinator, []*ibctesting.TestChain) {
	t.Helper()

	coord := &ibctesting.Coordinator{
		T:      t,
		Chains: make(map[string]*ibctesting.TestChain),
	}

	chains := make([]*ibctesting.TestChain, 0, n)
	for i := 0; i < n; i++ {
		// EVM-format chain id; the EVM chain id is parsed out of it.
		evmID := int64(1449990 + i)
		chainID := "cbdc_" + big.NewInt(evmID).String() + "-1"
		chain, _ := NewIBCTestChain(t, coord, chainID, big.NewInt(evmID))
		chains = append(chains, chain)
	}

	// Align the coordinator clock with the chains' genesis time. The harness inits
	// each chain at time.Now(), while ibctesting's default epoch is in the past;
	// without this the first ibctesting block would move time backwards and light
	// client creation would fail.
	coord.CurrentTime = time.Now().UTC().Add(time.Second)

	for _, chain := range chains {
		chain.ProposedHeader = cmtproto.Header{
			ChainID: chain.ChainID,
			Height:  chain.App.LastBlockHeight() + 1,
			Time:    coord.CurrentTime,
		}
		// Commit one block so LatestCommittedHeader is populated; clients are
		// created against it.
		chain.NextBlock()
		coord.CurrentTime = coord.CurrentTime.Add(time.Second).UTC()
	}

	return coord, chains
}
