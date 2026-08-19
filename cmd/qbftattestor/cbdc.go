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
	// Refused rather than widened: a pre-epoch block time would wrap into an
	// enormous uint64 and be SIGNED as this height's timestamp. The light client
	// stores a height's timestamp forever and freezes on seeing a second, so a
	// wrapped value here is not recoverable.
	sec := t.Unix()
	if sec < 0 {
		return 0, fmt.Errorf("height %d reports a pre-1970 block time (%d), refusing to attest it", height, sec)
	}
	return uint64(sec), nil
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

// provenAbsent returns nil only when cbdc-node has POSITIVELY shown that no
// value exists at path as of height. This backs the timeout attestation --
// the signature that releases the counterparty's escrow -- so every ambiguous
// outcome must land on the error side. The trap is that "no value" is the
// natural result of half a dozen failures that prove nothing: the SDK's IAVL
// store answers a query for a PRUNED OR NONEXISTENT version with code 0 and
// an empty value (only the log mentions the missing version), which without
// countermeasures is byte-for-byte identical to genuine absence.
//
// The countermeasure is prove=1. With proving requested, the store must build
// an absence proof from the tree at exactly that version, and rootmulti turns
// "version not available" into a hard error (non-zero code) instead of an
// empty success. So the acceptance test is: code 0, AND the response echoes
// the height we asked about, AND proof ops are present -- the node did the
// work of proving absence, we are not inferring it from silence. We do not
// verify the IAVL proof itself: the node is our own trust anchor (the same
// one every membership attestation reads), and what prove=1 buys is the
// disambiguation, not extra trust.
func (c *cbdcClient) provenAbsent(ctx context.Context, path []byte, height uint64) error {
	// height 0 means "latest" to the RPC, and prove=1 is rejected below height
	// 2 anyway; a floating height must never anchor an absence claim.
	if height < 2 {
		return fmt.Errorf("refusing to attest absence at height %d: absence is only meaningful at a fixed height above 1", height)
	}
	q := url.Values{}
	q.Set("path", `"store/ibc/key"`)
	q.Set("data", "0x"+hex.EncodeToString(path))
	q.Set("height", fmt.Sprintf("%d", height))
	// "true", not "1": the RPC's HTTP arg parser decodes prove as a JSON bool
	// and 500s on a number, which lands in the "node could not answer" branch
	// below -- every absence request refused, the refund path dead on arrival.
	q.Set("prove", "true")

	var out struct {
		Result struct {
			Response struct {
				Value    string `json:"value"`
				Code     int    `json:"code"`
				Log      string `json:"log"`
				Height   string `json:"height"`
				ProofOps *struct {
					Ops []json.RawMessage `json:"ops"`
				} `json:"proofOps"`
			} `json:"response"`
		} `json:"result"`
	}
	if err := c.get(ctx, "/abci_query?"+q.Encode(), &out); err != nil {
		return fmt.Errorf("node could not answer, which proves nothing: %w", err)
	}
	resp := out.Result.Response
	if resp.Code != 0 {
		return fmt.Errorf("abci query failed (code %d): %s -- a failed query is not absence", resp.Code, resp.Log)
	}
	if resp.Height != fmt.Sprintf("%d", height) {
		return fmt.Errorf("node answered for height %s, not the requested %d -- refusing to attest absence at a height the node did not evaluate", resp.Height, height)
	}
	if resp.ProofOps == nil || len(resp.ProofOps.Ops) == 0 {
		return fmt.Errorf("node returned no proof ops for height %d -- an unproven empty answer is indistinguishable from a pruned or missing version, refusing", height)
	}
	if resp.Value != "" {
		return fmt.Errorf("a value EXISTS at that path and height -- the packet was received; attesting its absence would release escrow that must not be released")
	}
	return nil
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
