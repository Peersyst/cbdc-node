package integration

import (
	"context"
	"crypto/ecdsa"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
	commitmenttypesv2 "github.com/cosmos/ibc-go/v10/modules/core/23-commitment/types/v2"

	"github.com/peersyst/cbdc-node/app"
	cbdccommon "github.com/peersyst/cbdc-node/testutil/integration/cbdc/common"
	cbdcintegration "github.com/peersyst/cbdc-node/testutil/integration/cbdc/integration"
	"github.com/peersyst/cbdc-node/x/qbftclient/prover"
	"github.com/peersyst/cbdc-node/x/qbftclient/prover/besu"
	qbfttypes "github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// storageWriterCode is a contract whose entire behavior is
// `sstore(calldata[0:32], calldata[32:64])` — enough to place a real packet
// commitment at the slot solidity-ibc-eureka would use, without needing Foundry to
// build the real contracts.
const storageWriterCode = "0x6008600c60003960086000f36020356000355500"

// liveChainID reads the chain id from the node instead of assuming one. Every
// Scenario A spoke is the same chain with a different chainId injected, so a
// hardcoded value restricts this test to whichever spoke it was written against:
// signing fails with "Wrong chainId", and the ClientState below would describe
// the wrong counterparty.
//
//nolint:revive // t *testing.T before ctx is the Go test-helper convention
func liveChainID(t *testing.T, ctx context.Context, c *rpc.Client) *big.Int {
	t.Helper()

	var hex string
	require.NoError(t, c.CallContext(ctx, &hex, "eth_chainId"))
	id, ok := new(big.Int).SetString(strings.TrimPrefix(hex, "0x"), 16)
	require.Truef(t, ok, "eth_chainId: cannot parse %q", hex)
	return id
}

// TestLive_InboundLegEndToEnd is the closest thing to the pilot that can be run
// without the counterparty's contracts: a real packet commitment written into a
// real Besu chain, proved by the real prover, and accepted by cbdc-node's real
// ClientKeeper.
//
// Everything crossing the boundary here is genuine — Besu's headers and committed
// seals, its Merkle-Patricia proofs, our client's verification path. What is
// simulated is only *who wrote the commitment*: a 20-byte stand-in rather than
// ICS20Transfer. The bytes at the slot are identical either way, which is the whole
// point of deriving the slot rather than being told it.
//
//	QBFT_BESU_RPC=http://127.0.0.1:8645 \
//	QBFT_BESU_KEY=<genesis-funded dev key> \
//	go test -tags=test ./tests/integration/ -run TestLive_InboundLegEndToEnd
func TestLive_InboundLegEndToEnd(t *testing.T) {
	rpcURL, keyHex := os.Getenv("QBFT_BESU_RPC"), os.Getenv("QBFT_BESU_KEY")
	if rpcURL == "" || keyHex == "" {
		t.Skip("QBFT_BESU_RPC and QBFT_BESU_KEY not set; skipping live end-to-end")
	}

	cbdccommon.SetupSdkConfig()
	ctx := context.Background()

	rpcClient, err := rpc.DialContext(ctx, rpcURL)
	require.NoError(t, err)
	defer rpcClient.Close()

	key, err := crypto.HexToECDSA(keyHex)
	require.NoError(t, err)
	from := crypto.PubkeyToAddress(key.PublicKey)

	chain := besu.New(rpcClient)

	// --- counterparty side: write a real packet commitment ------------------

	contract := liveDeploy(t, ctx, rpcClient, key, from)

	packet := channeltypesv2.Packet{
		Sequence:          1,
		SourceClient:      "qbft-0",
		DestinationClient: "07-tendermint-0",
		//nolint:gosec // block time is always after the unix epoch, so the conversion cannot wrap
		TimeoutTimestamp: uint64(time.Now().Add(time.Hour).Unix()),
		Payloads: []channeltypesv2.Payload{{
			SourcePort:      "transfer",
			DestinationPort: "transfer",
			Version:         "ics20-1",
			Encoding:        "application/x-solidity-abi",
			Value:           []byte("live-end-to-end"),
		}},
	}
	commitment := channeltypesv2.CommitPacket(packet)
	require.Len(t, commitment, 32)

	slot := qbfttypes.PacketCommitmentSlot(packet.SourceClient, packet.Sequence)
	writtenAt := liveSend(t, ctx, rpcClient, key, from, &contract, append(slot.Bytes(), commitment...))
	t.Logf("commitment written at block %d, contract %s", writtenAt, contract)

	// Trust a height before the write, so the client has to be advanced to reach it.
	trustedHeight := writtenAt - 1
	trustedHeader, err := chain.HeaderByNumber(ctx, trustedHeight)
	require.NoError(t, err, "fetching the trusted header")
	trustedSet, err := qbfttypes.HeaderValidators(trustedHeader)
	require.NoError(t, err)

	// --- cbdc-node side: create the client, advance it, verify the proof ----

	_, chains := cbdcintegration.NewIBCCoordinator(t, 1)
	testChain := chains[0]
	a := testChain.App.(*app.App)
	cdc := a.AppCodec()
	k := a.GetIBCKeeper().ClientKeeper
	sdkCtx := testChain.GetContext()

	consensusState, err := qbfttypes.NewConsensusState(trustedHeader)
	require.NoError(t, err)

	// The clock bounds are deliberately wide. The test harness's block time and
	// Besu's wall clock are unrelated, and what is under test here is byte
	// agreement, not time policy — which VerifyHeader's own unit tests cover.
	clientStateBz, err := cdc.Marshal(&qbfttypes.ClientState{
		//nolint:gosec // a Besu chain id is small and positive
		ChainId:            uint64(liveChainID(t, ctx, rpcClient).Int64()),
		TrustingPeriod:     uint64((100 * 365 * 24 * time.Hour) / time.Second),
		MaxClockDrift:      uint64((100 * 365 * 24 * time.Hour) / time.Second),
		LatestHeight:       trustedHeight,
		IbcContractAddress: contract.Bytes(),
	})
	require.NoError(t, err)
	consensusStateBz, err := cdc.Marshal(consensusState)
	require.NoError(t, err)

	clientID, err := k.CreateClient(sdkCtx, qbfttypes.ClientType, clientStateBz, consensusStateBz)
	require.NoError(t, err, "creating a client from a real Besu header")

	// Advance the client with real headers, exactly as cmd/qbftrelay would.
	p := prover.New(chain, contract)
	headers, err := p.UpdateChain(ctx, trustedSet, trustedHeight, writtenAt)
	require.NoError(t, err, "assembling the update chain")
	require.NotEmpty(t, headers)

	for i, h := range headers {
		require.NoError(t, k.UpdateClient(sdkCtx, clientID, h),
			"real header %d of %d must be accepted by the client", i+1, len(headers))
	}
	require.Equal(t, clienttypes.NewHeight(0, writtenAt), k.GetClientLatestHeight(sdkCtx, clientID),
		"the client must reach the height the commitment was written at")

	// The proof, produced by the real prover from real chain state.
	storageProof, err := p.PacketCommitmentProof(ctx, packet.SourceClient, packet.Sequence, writtenAt)
	require.NoError(t, err, "producing the commitment proof")
	proofBz, err := cdc.Marshal(storageProof)
	require.NoError(t, err)

	path := commitmenttypesv2.NewMerklePath(
		qbfttypes.PacketCommitmentPath(packet.SourceClient, packet.Sequence))

	// This is the assertion the whole corridor rests on.
	require.NoError(t,
		k.VerifyMembership(sdkCtx, clientID, clienttypes.NewHeight(0, writtenAt), 0, 0, proofBz, path, commitment),
		"a real commitment, proved from a real chain, must verify through the real client")

	// And the negative: the same proof must not authenticate a different packet.
	other := packet
	other.TimeoutTimestamp++
	require.Error(t,
		k.VerifyMembership(sdkCtx, clientID, clienttypes.NewHeight(0, writtenAt), 0, 0, proofBz, path,
			channeltypesv2.CommitPacket(other)),
		"a proof must not authenticate a packet other than the one committed")
}

//nolint:revive // t *testing.T before ctx is the Go test-helper convention
func liveDeploy(t *testing.T, ctx context.Context, c *rpc.Client, key *ecdsa.PrivateKey, from common.Address) common.Address {
	t.Helper()

	code, err := hexutil.Decode(storageWriterCode)
	require.NoError(t, err)
	liveSend(t, ctx, c, key, from, nil, code)

	nonce := liveNonce(t, ctx, c, from)
	return crypto.CreateAddress(from, nonce-1)
}

//nolint:revive // t *testing.T before ctx is the Go test-helper convention
func liveSend(t *testing.T, ctx context.Context, c *rpc.Client, key *ecdsa.PrivateKey, from common.Address, to *common.Address, data []byte) uint64 {
	t.Helper()

	tx := ethtypes.NewTx(&ethtypes.LegacyTx{
		Nonce:    liveNonce(t, ctx, c, from),
		To:       to,
		Gas:      1_000_000,
		GasPrice: big.NewInt(0),
		Data:     data,
	})
	signed, err := ethtypes.SignTx(tx, ethtypes.LatestSignerForChainID(liveChainID(t, ctx, c)), key)
	require.NoError(t, err)
	raw, err := signed.MarshalBinary()
	require.NoError(t, err)

	var hash common.Hash
	require.NoError(t, c.CallContext(ctx, &hash, "eth_sendRawTransaction", hexutil.Encode(raw)))

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var receipt struct {
			BlockNumber hexutil.Uint64 `json:"blockNumber"`
			Status      hexutil.Uint64 `json:"status"`
		}
		if err := c.CallContext(ctx, &receipt, "eth_getTransactionReceipt", hash); err == nil && receipt.BlockNumber != 0 {
			require.EqualValues(t, 1, receipt.Status, "transaction reverted")
			return uint64(receipt.BlockNumber)
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("transaction %s was not mined in time", hash)
	return 0
}

//nolint:revive // t *testing.T before ctx is the Go test-helper convention
func liveNonce(t *testing.T, ctx context.Context, c *rpc.Client, addr common.Address) uint64 {
	t.Helper()
	var n hexutil.Uint64
	require.NoError(t, c.CallContext(ctx, &n, "eth_getTransactionCount", addr, "pending"))
	return uint64(n)
}
