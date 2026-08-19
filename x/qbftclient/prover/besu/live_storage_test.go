package besu_test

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

	"github.com/peersyst/cbdc-node/x/qbftclient/prover/besu"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// storageWriterCode deploys a contract whose whole behavior is
// `sstore(calldata[0:32], calldata[32:64])`.
//
// It stands in for ICS20Transfer for one purpose only: writing a chosen 32-byte
// value at a chosen slot, so a real storage proof can be taken over the slot our
// own derivation computes. Deploying the real contracts needs Foundry and is LNET's
// job anyway; what has to be checked here is that our slot arithmetic and proof
// verification agree with a real EVM and a real trie.
//
//	init:    6008600c60003960086000f3   copy 8 bytes of runtime from offset 12, return
//	runtime: 6020356000355500           value=calldata[32], key=calldata[0], SSTORE, STOP
const storageWriterCode = "0x6008600c60003960086000f36020356000355500"

// chainIDOf reads the chain id from the node rather than assuming one. Every
// Scenario A spoke is the same chain with a different chainId injected, so a
// hardcoded value silently restricts this test to whichever spoke it was written
// against -- it fails with "Wrong chainId" on every other one.
//
//nolint:revive // t *testing.T before ctx is the Go test-helper convention
func chainIDOf(t *testing.T, ctx context.Context, c *rpc.Client) *big.Int {
	t.Helper()

	var hex string
	if err := c.CallContext(ctx, &hex, "eth_chainId"); err != nil {
		t.Fatalf("eth_chainId: %v", err)
	}
	id, ok := new(big.Int).SetString(strings.TrimPrefix(hex, "0x"), 16)
	if !ok {
		t.Fatalf("eth_chainId: cannot parse %q", hex)
	}
	return id
}

// liveRPC returns a raw RPC client, or skips. QBFT_BESU_KEY must hold the hex
// private key of a genesis-funded account — a devnet key, never a real one.
func liveRPC(t *testing.T) (*rpc.Client, string) {
	t.Helper()

	url := os.Getenv("QBFT_BESU_RPC")
	key := os.Getenv("QBFT_BESU_KEY")
	if url == "" || key == "" {
		t.Skip("QBFT_BESU_RPC and QBFT_BESU_KEY not set; skipping live storage checks")
	}

	c, err := rpc.DialContext(context.Background(), url)
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	t.Cleanup(c.Close)
	return c, key
}

// TestLive_PacketCommitmentSlotProvesAgainstRealStorage is the last link: a value
// written at the slot PacketCommitmentSlot computes, proved out of a real Besu trie
// and verified by the same code the light client runs.
//
// It exercises the ERC-7201 namespace arithmetic, Solidity's mapping-slot rule, the
// storage proof, and the leading-zero trimming — the commitment below starts with a
// zero byte on purpose, because that is the case a naive comparison gets wrong.
func TestLive_PacketCommitmentSlotProvesAgainstRealStorage(t *testing.T) {
	rpcClient, keyHex := liveRPC(t)
	ctx := context.Background()
	client := besu.New(rpcClient)

	key, err := crypto.HexToECDSA(keyHex)
	if err != nil {
		t.Fatalf("parse key: %v", err)
	}
	from := crypto.PubkeyToAddress(key.PublicKey)

	contract := deploy(t, ctx, rpcClient, key, from)
	t.Logf("storage-writer contract at %s", contract)

	const clientID = "qbft-0"
	const sequence = 1
	slot := types.PacketCommitmentSlot(clientID, sequence)
	commitment := common.HexToHash("0x00cafebabe112233445566778899aabbccddeeff00112233445566778899aabb")

	// calldata is slot || value, which the runtime SSTOREs directly.
	writeAt := send(t, ctx, rpcClient, key, from, &contract, append(slot.Bytes(), commitment.Bytes()...))

	header, err := client.HeaderByNumber(ctx, writeAt)
	if err != nil {
		t.Fatalf("header at %d: %v", writeAt, err)
	}

	proof, err := client.ProofAt(ctx, contract, []common.Hash{slot}, writeAt)
	if err != nil {
		t.Fatalf("ProofAt: %v", err)
	}

	if err := types.VerifyCommitment(
		header.Root, contract, slot, commitment,
		proof.AccountProof, proof.StorageProofs[0],
	); err != nil {
		t.Fatalf("a commitment written at our derived slot must verify out of real storage: %v", err)
	}

	// And the slot next door must prove absent, which is the timeout path.
	absent := types.PacketReceiptSlot(clientID, sequence)
	absentProof, err := client.ProofAt(ctx, contract, []common.Hash{absent}, writeAt)
	if err != nil {
		t.Fatalf("ProofAt (absent): %v", err)
	}
	if err := types.VerifyStorageAbsent(
		header.Root, contract, absent,
		absentProof.AccountProof, absentProof.StorageProofs[0],
	); err != nil {
		t.Errorf("an unwritten receipt slot must prove absent: %v", err)
	}
}

//nolint:revive // t *testing.T before ctx is the Go test-helper convention
func deploy(t *testing.T, ctx context.Context, c *rpc.Client, key *ecdsa.PrivateKey, from common.Address) common.Address {
	t.Helper()

	code, err := hexutil.Decode(storageWriterCode)
	if err != nil {
		t.Fatalf("decode init code: %v", err)
	}
	send(t, ctx, c, key, from, nil, code)

	// The contract address is deterministic from the deployer and the nonce used.
	nonce := nonceOf(t, ctx, c, from)
	return crypto.CreateAddress(from, nonce-1)
}

// send signs and submits a transaction, waits for it to be mined, and returns the
// block it landed in.
//
//nolint:revive // t *testing.T before ctx is the Go test-helper convention
func send(t *testing.T, ctx context.Context, c *rpc.Client, key *ecdsa.PrivateKey, from common.Address, to *common.Address, data []byte) uint64 {
	t.Helper()

	nonce := nonceOf(t, ctx, c, from)

	tx := ethtypes.NewTx(&ethtypes.LegacyTx{
		Nonce:    nonce,
		To:       to,
		Gas:      1_000_000,
		GasPrice: big.NewInt(0), // zeroBaseFee
		Data:     data,
	})

	signed, err := ethtypes.SignTx(tx, ethtypes.LatestSignerForChainID(chainIDOf(t, ctx, c)), key)
	if err != nil {
		t.Fatalf("sign tx: %v", err)
	}
	raw, err := signed.MarshalBinary()
	if err != nil {
		t.Fatalf("encode tx: %v", err)
	}

	var hash common.Hash
	if err := c.CallContext(ctx, &hash, "eth_sendRawTransaction", hexutil.Encode(raw)); err != nil {
		t.Fatalf("eth_sendRawTransaction: %v", err)
	}

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var receipt struct {
			BlockNumber hexutil.Uint64 `json:"blockNumber"`
			Status      hexutil.Uint64 `json:"status"`
		}
		err := c.CallContext(ctx, &receipt, "eth_getTransactionReceipt", hash)
		if err == nil && receipt.BlockNumber != 0 {
			if receipt.Status != 1 {
				t.Fatalf("transaction %s reverted", hash)
			}
			return uint64(receipt.BlockNumber)
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("transaction %s was not mined in time", hash)
	return 0
}

//nolint:revive // t *testing.T before ctx is the Go test-helper convention
func nonceOf(t *testing.T, ctx context.Context, c *rpc.Client, addr common.Address) uint64 {
	t.Helper()
	var n hexutil.Uint64
	if err := c.CallContext(ctx, &n, "eth_getTransactionCount", addr, "pending"); err != nil {
		t.Fatalf("eth_getTransactionCount: %v", err)
	}
	return uint64(n)
}
