// Package besu implements prover.ChainReader against a live Besu JSON-RPC
// endpoint.
//
// Everything here is I/O. The one piece of judgement is the self-check in
// HeaderByNumber, which is described there and is the reason this package exists
// rather than a bare ethclient call.
package besu

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient/gethclient"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/peersyst/cbdc-node/x/qbftclient/prover"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// Client reads a Besu node over JSON-RPC.
type Client struct {
	rpc  *rpc.Client
	geth *gethclient.Client
}

// Dial connects to a Besu JSON-RPC endpoint.
func Dial(ctx context.Context, url string) (*Client, error) {
	c, err := rpc.DialContext(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("besu: dialling %s: %w", url, err)
	}
	return New(c), nil
}

// New wraps an existing RPC client.
func New(c *rpc.Client) *Client {
	return &Client{rpc: c, geth: gethclient.New(c)}
}

// Close releases the underlying connection.
func (c *Client) Close() { c.rpc.Close() }

// HeaderByNumber fetches a block header and proves our encoding of it is correct
// before handing it on.
//
// JSON-RPC returns a header as fields, not as RLP, so it has to be reassembled —
// and the light client's whole security rests on the reassembly being byte-exact,
// because every hash is taken over those bytes. A field this node populates and
// go-ethereum's struct ignores, or an encoding difference in extraData, produces a
// header that looks fine and fails every signature check.
//
// So the reassembled header is hashed with our own QBFT block-hash implementation
// and compared against the hash the node reported. They agree only if our RLP
// encoding, our extraData codec and Besu's all match. A mismatch is a bug here, not
// a consensus event, and it stops at this boundary rather than surfacing as an
// unexplainable verification failure on-chain.
func (c *Client) HeaderByNumber(ctx context.Context, height uint64) (*ethtypes.Header, error) {
	var raw json.RawMessage
	if err := c.rpc.CallContext(ctx, &raw, "eth_getBlockByNumber", hexutil.Uint64(height), false); err != nil {
		return nil, fmt.Errorf("besu: eth_getBlockByNumber(%d): %w", height, err)
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("besu: no block at height %d", height)
	}

	var header ethtypes.Header
	if err := json.Unmarshal(raw, &header); err != nil {
		return nil, fmt.Errorf("besu: decoding header %d: %w", height, err)
	}

	var reported struct {
		Hash common.Hash `json:"hash"`
	}
	if err := json.Unmarshal(raw, &reported); err != nil {
		return nil, fmt.Errorf("besu: reading reported hash for %d: %w", height, err)
	}

	computed, err := types.BlockHash(&header)
	if err != nil {
		return nil, fmt.Errorf("besu: hashing header %d: %w", height, err)
	}
	if computed != reported.Hash {
		return nil, fmt.Errorf(
			"besu: re-encoded header %d hashes to %s but the node reports %s — our header encoding does not match this chain's",
			height, computed, reported.Hash)
	}

	return &header, nil
}

// ProofAt returns eth_getProof material for slots under account.
func (c *Client) ProofAt(
	ctx context.Context,
	account common.Address,
	slots []common.Hash,
	height uint64,
) (*prover.AccountProof, error) {
	keys := make([]string, len(slots))
	for i, s := range slots {
		keys[i] = s.Hex()
	}

	res, err := c.geth.GetProof(ctx, account, keys, new(big.Int).SetUint64(height))
	if err != nil {
		return nil, fmt.Errorf("besu: eth_getProof(%s, %d): %w", account, height, err)
	}
	if len(res.StorageProof) != len(slots) {
		return nil, fmt.Errorf("besu: asked for %d slots, got %d proofs", len(slots), len(res.StorageProof))
	}

	out := &prover.AccountProof{}
	if out.AccountProof, err = decodeNodes(res.AccountProof); err != nil {
		return nil, fmt.Errorf("besu: account proof: %w", err)
	}
	for i, sp := range res.StorageProof {
		nodes, err := decodeNodes(sp.Proof)
		if err != nil {
			return nil, fmt.Errorf("besu: storage proof %d: %w", i, err)
		}
		out.StorageProofs = append(out.StorageProofs, nodes)
	}
	return out, nil
}

// decodeNodes turns the hex-encoded trie nodes of an eth_getProof response into
// bytes. An empty list is valid: a slot under an empty storage trie has no nodes to
// walk, which is the state a freshly deployed contract is in.
func decodeNodes(hexNodes []string) ([][]byte, error) {
	out := make([][]byte, 0, len(hexNodes))
	for i, h := range hexNodes {
		bz, err := hexutil.Decode(h)
		if err != nil {
			return nil, fmt.Errorf("node %d: %w", i, err)
		}
		out = append(out, bz)
	}
	return out, nil
}

// Compile-time proof that this satisfies what the prover needs.
var _ prover.ChainReader = (*Client)(nil)
