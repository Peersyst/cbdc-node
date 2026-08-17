package integration

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	sdkmath "cosmossdk.io/math"
	sdktypes "github.com/cosmos/cosmos-sdk/types"

	ratelimittypes "github.com/cosmos/ibc-apps/modules/rate-limiting/v10/types"
	transfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	clientv2types "github.com/cosmos/ibc-go/v10/modules/core/02-client/v2/types"

	"github.com/peersyst/cbdc-node/app"
	cbdccommon "github.com/peersyst/cbdc-node/testutil/integration/cbdc/common"
	cbdcintegration "github.com/peersyst/cbdc-node/testutil/integration/cbdc/integration"
	qbfttestutil "github.com/peersyst/cbdc-node/x/qbftclient/testutil"
	qbfttypes "github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// The merkle prefix the counterparty must be registered with. "aWJj" is base64 for
// "ibc", the store name; the empty second element is the path within it.
//
// Runbook T8.3 / §2.18: a one-element prefix is accepted at registration, fails on
// the first receive, and the counterparty cannot be re-registered — so recovery
// means a new client, and under DEC-5 a new client id means a new escrow address
// and a new voucher denom. It is the most expensive silent mistake in the deploy.
var (
	correctPrefix = [][]byte{[]byte("ibc"), {}}
	brokenPrefix  = [][]byte{[]byte("ibc")}
)

// TestQBFTPilot_DeploySteps rehearses the cbdc-node half of the pilot deployment —
// build-order steps 5.4 to 5.6 — against the real keepers.
//
// It exists because each of these steps fails silently in a different way: a wrong
// merkle prefix surfaces only on the first receive, an eth-derived relayer address
// simply never matches, and missing rate limits leave outflows unbounded with no
// error anywhere. Rehearsing them turns three silent traps into assertions.
func TestQBFTPilot_DeploySteps(t *testing.T) {
	cbdccommon.SetupSdkConfig()

	_, chains := cbdcintegration.NewIBCCoordinator(t, 1)
	chain := chains[0]
	a := chain.App.(*app.App)
	cdc := a.AppCodec()
	ctx := chain.GetContext()

	k := a.GetIBCKeeper().ClientKeeper
	kv2 := a.GetIBCKeeper().ClientV2Keeper

	// 5.4a — create the QBFT client, as cmd/qbftinit would.
	keys := qbfttestutil.Keys(t, 4)
	state := qbfttestutil.NewState(t, qbftContract, map[common.Hash][]byte{})
	//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
	now := uint64(ctx.BlockTime().Unix())

	genesis := qbfttestutil.SealedHeader(t, keys, qbfttestutil.HeaderOpts{
		Height: 100, Time: now - 4, Seals: 3, StateRoot: state.Root,
	})
	consensusState, err := qbfttypes.NewConsensusState(genesis)
	require.NoError(t, err)

	clientStateBz, err := cdc.Marshal(&qbfttypes.ClientState{
		ChainId:            qbftChainID,
		TrustingPeriod:     qbftTrustingPeriod,
		MaxClockDrift:      qbftClockDrift,
		LatestHeight:       100,
		IbcContractAddress: qbftContract.Bytes(),
	})
	require.NoError(t, err)
	consensusStateBz, err := cdc.Marshal(consensusState)
	require.NoError(t, err)

	clientID, err := k.CreateClient(ctx, qbfttypes.ClientType, clientStateBz, consensusStateBz)
	require.NoError(t, err, "5.4a: MsgCreateClient")

	t.Run("5.4b counterparty registered with the two-element merkle prefix", func(t *testing.T) {
		const counterpartyClientID = "qbft-0" // the client of cbdc-node, on the spoke

		kv2.SetClientCounterparty(ctx, clientID,
			clientv2types.NewCounterpartyInfo(correctPrefix, counterpartyClientID))

		got, ok := kv2.GetClientCounterparty(ctx, clientID)
		require.True(t, ok, "counterparty must be registered")
		require.Equal(t, counterpartyClientID, got.ClientId)

		// This is the assertion the deploy checklist turns on. Anything other than
		// exactly ["aWJj", ""] is unrecoverable once packets start flowing.
		require.Len(t, got.MerklePrefix, 2,
			"merkle prefix must have two elements — a one-element prefix fails on first receive and cannot be re-registered")
		require.Equal(t, []byte("ibc"), got.MerklePrefix[0])
		require.Empty(t, got.MerklePrefix[1])
	})

	t.Run("5.4b the broken one-element prefix is accepted at registration", func(t *testing.T) {
		// Recorded, not fixed: the point is that nothing stops it here. Registration
		// succeeds and the mistake is invisible until the first receive, which is
		// precisely why it has to be checked at deploy time.
		other, err := k.CreateClient(ctx, qbfttypes.ClientType, clientStateBz, consensusStateBz)
		require.NoError(t, err)

		kv2.SetClientCounterparty(ctx, other, clientv2types.NewCounterpartyInfo(brokenPrefix, "qbft-0"))

		got, ok := kv2.GetClientCounterparty(ctx, other)
		require.True(t, ok)
		require.Len(t, got.MerklePrefix, 1,
			"the chain accepts a one-element prefix — only the deploy check catches it")
	})

	t.Run("5.5 allowed_relayers takes a cosmos bech32 address", func(t *testing.T) {
		// §2.19.5: the allowlist gates MsgUpdateClient, so whatever performs the
		// T8.7 heartbeat must be on it — and the entry must be the signer's cosmos
		// secp256k1 bech32 address. An eth-derived address is a different string and
		// simply never matches; nothing reports that it was configured wrongly.
		relayer := chain.SenderAccount.GetAddress().String()

		kv2.SetConfig(ctx, clientID, clientv2types.NewConfig(relayer))

		cfg := kv2.GetConfig(ctx, clientID)
		require.Equal(t, []string{relayer}, cfg.AllowedRelayers)
		require.True(t, cfg.IsAllowedRelayer(chain.SenderAccount.GetAddress()),
			"the configured signer must pass the allowlist check")

		// A different account must not, which is what makes the setting meaningful.
		require.False(t, cfg.IsAllowedRelayer(chain.SenderAccounts[1].SenderAccount.GetAddress()),
			"an account outside the allowlist must be rejected")
	})

	t.Run("5.6 the client-keyed rate limit cannot be set before the voucher exists", func(t *testing.T) {
		// T8.4 says v2 quotas are keyed by client id and fail silently when missing,
		// so the instinct is to add them at deploy time, before any value moves.
		// The module refuses: AddRateLimit computes a percentage of the denom's
		// supply and rejects a zero channel value.
		//
		// So the quota cannot exist before the first voucher does — see the ordering
		// note this test pins below.
		voucher := "ibc/" + clientID

		err := a.RateLimitKeeper.AddRateLimit(ctx, &ratelimittypes.MsgAddRateLimit{
			Authority:         a.RateLimitKeeper.GetAuthority(),
			Denom:             voucher,
			ChannelOrClientId: clientID,
			MaxPercentSend:    sdkmath.NewInt(10),
			MaxPercentRecv:    sdkmath.NewInt(10),
			DurationHours:     24,
		})
		require.ErrorIs(t, err, ratelimittypes.ErrZeroChannelValue,
			"a quota on a denom with no supply must be refused — this is the ordering constraint, not a bug")
	})

	t.Run("5.6 the rate limit applies once the voucher has supply", func(t *testing.T) {
		voucher := "ibc/" + clientID

		// Stand in for the first inbound transfer, which is what brings the voucher
		// denom into existence.
		coins := sdktypes.NewCoins(sdktypes.NewCoin(voucher, sdkmath.NewInt(1_000_000)))
		require.NoError(t, a.BankKeeper.MintCoins(ctx, transfertypes.ModuleName, coins),
			"minting a voucher to give the denom supply")

		err := a.RateLimitKeeper.AddRateLimit(ctx, &ratelimittypes.MsgAddRateLimit{
			Authority:         a.RateLimitKeeper.GetAuthority(),
			Denom:             voucher,
			ChannelOrClientId: clientID,
			MaxPercentSend:    sdkmath.NewInt(10),
			MaxPercentRecv:    sdkmath.NewInt(10),
			DurationHours:     24,
		})
		require.NoError(t, err, "adding a client-keyed rate limit once supply exists")

		limit, found := a.RateLimitKeeper.GetRateLimit(ctx, voucher, clientID)
		require.True(t, found, "the rate limit must be keyed by client id, not by channel")
		require.Equal(t, clientID, limit.Path.ChannelOrClientId)
	})
}
