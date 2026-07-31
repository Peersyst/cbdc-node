package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// cbdcClient is the attestor's OWN view of cbdc-node. It deliberately shares no
// code path with the relayer: the point of the sidecar is that its answers come
// from its own query, not from whoever is asking it to sign.
type cbdcClient struct {
	rpc string
}

func (c *cbdcClient) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.rpc+path, nil)
	if err != nil {
		return err
	}
	cl := &http.Client{Timeout: 10 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("rpc %s: status %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// blockTimeSeconds returns the consensus timestamp of a block, in unix seconds.
//
// Seconds, not nanoseconds: the contract stores and compares seconds, and the
// v1 nanosecond convention is a documented trap on this corridor.
func (c *cbdcClient) blockTimeSeconds(ctx context.Context, height uint64) (uint64, error) {
	var out struct {
		Result struct {
			Block struct {
				Header struct {
					Time   string `json:"time"`
					Height string `json:"height"`
				} `json:"header"`
			} `json:"block"`
		} `json:"result"`
	}
	if err := c.get(ctx, fmt.Sprintf("/block?height=%d", height), &out); err != nil {
		return 0, err
	}
	if out.Result.Block.Header.Time == "" {
		return 0, fmt.Errorf("height %d not found on this node", height)
	}
	t, err := time.Parse(time.RFC3339Nano, out.Result.Block.Header.Time)
	if err != nil {
		return 0, fmt.Errorf("parse block time: %w", err)
	}
	return uint64(t.Unix()), nil
}

// commitment reads a packet commitment straight out of cbdc-node's IBC store.
// An absent commitment is an error, never a zero value: signing a zero would
// attest that a packet exists when it does not.
func (c *cbdcClient) commitment(ctx context.Context, path []byte, height uint64) ([32]byte, error) {
	var zero [32]byte
	q := url.Values{}
	q.Set("path", `"store/ibc/key"`)
	q.Set("data", "0x"+hex.EncodeToString(path))
	q.Set("height", fmt.Sprintf("%d", height))

	var out struct {
		Result struct {
			Response struct {
				Value string `json:"value"`
				Code  int    `json:"code"`
				Log   string `json:"log"`
			} `json:"response"`
		} `json:"result"`
	}
	if err := c.get(ctx, "/abci_query?"+q.Encode(), &out); err != nil {
		return zero, err
	}
	if out.Result.Response.Code != 0 {
		return zero, fmt.Errorf("abci query failed: %s", out.Result.Response.Log)
	}
	if out.Result.Response.Value == "" {
		return zero, fmt.Errorf("no commitment at that path and height -- refusing to attest a packet this node cannot see")
	}
	raw, err := base64.StdEncoding.DecodeString(out.Result.Response.Value)
	if err != nil {
		return zero, fmt.Errorf("decode commitment: %w", err)
	}
	if len(raw) != 32 {
		return zero, fmt.Errorf("commitment is %d bytes, want 32", len(raw))
	}
	copy(zero[:], raw)
	return zero, nil
}

// blockHash returns a block's hash (/block -> result.block_id.hash).
//
// Block 1's hash is the chain-INSTANCE identity the re-genesis check records:
// it changes on every re-genesis (genesis time and app hash feed it) even when
// the chain id is reused, which the /status network field cannot detect.
func (c *cbdcClient) blockHash(ctx context.Context, height uint64) (string, error) {
	var out struct {
		Result struct {
			BlockID struct {
				Hash string `json:"hash"`
			} `json:"block_id"`
		} `json:"result"`
	}
	if err := c.get(ctx, fmt.Sprintf("/block?height=%d", height), &out); err != nil {
		return "", err
	}
	if out.Result.BlockID.Hash == "" {
		return "", fmt.Errorf("height %d not found on this node", height)
	}
	return out.Result.BlockID.Hash, nil
}

// network reports the chain id the node itself claims (/status ->
// node_info.network), so startup can refuse a node that is not the chain this
// process was configured to attest.
func (c *cbdcClient) network(ctx context.Context) (string, error) {
	var out struct {
		Result struct {
			NodeInfo struct {
				Network string `json:"network"`
			} `json:"node_info"`
		} `json:"result"`
	}
	if err := c.get(ctx, "/status", &out); err != nil {
		return "", err
	}
	if out.Result.NodeInfo.Network == "" {
		return "", fmt.Errorf("node reported no network in /status")
	}
	return out.Result.NodeInfo.Network, nil
}

// latestHeight reports the head this node has actually seen.
func (c *cbdcClient) latestHeight(ctx context.Context) (uint64, error) {
	var out struct {
		Result struct {
			SyncInfo struct {
				LatestBlockHeight string `json:"latest_block_height"`
			} `json:"sync_info"`
		} `json:"result"`
	}
	if err := c.get(ctx, "/status", &out); err != nil {
		return 0, err
	}
	var h uint64
	if _, err := fmt.Sscanf(out.Result.SyncInfo.LatestBlockHeight, "%d", &h); err != nil {
		return 0, fmt.Errorf("parse height: %w", err)
	}
	return h, nil
}
