package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
)

// Both clients shell out to cast/cbdcd for anything that signs or proves.
// That is deliberate: this daemon owns orchestration, not custody, and the
// proving tools are the ones already exercised against the live rig.

type besuClient struct {
	rpc string

	// lastScanned is the highest block a SendPacket log has been seen in.
	// Subsequent eth_getLogs queries start here instead of 0, so the scan
	// window stops growing with chain length.
	lastScanned uint64
}

type sendPacket struct {
	sequence uint64
	txHash   string
}

func (b *besuClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.rpc, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if out.Error != nil {
		return nil, fmt.Errorf("%s: %s", method, out.Error.Message)
	}
	return out.Result, nil
}

// sendPackets lists SendPacket events emitted by the router for clientID.
func (b *besuClient) sendPackets(ctx context.Context, router, clientID string) ([]sendPacket, error) {
	// keccak256("SendPacket(string,uint256,(uint64,string,string,uint64,(string,string,string,string,bytes)[]))")
	const topic = "0xab3a4458a269be61dfa43faa33aa7b1f5d570716f83ad078bc2ba5dab039abae"
	// A string indexed parameter is stored as the KECCAK256 of the string, so
	// Topics[1] must be matched against the hash of our client id -- without
	// this, a second client on the same router would have its sequences
	// relayed as ours. EqualFold because eth_getLogs returns lowercase hex.
	clientTopic := crypto.Keccak256Hash([]byte(clientID)).Hex()
	res, err := b.call(ctx, "eth_getLogs", []any{map[string]any{
		"address": router, "fromBlock": fmt.Sprintf("0x%x", b.lastScanned), "toBlock": "latest", "topics": []any{topic},
	}})
	if err != nil {
		return nil, err
	}
	var logs []struct {
		Topics      []string `json:"topics"`
		TxHash      string   `json:"transactionHash"`
		BlockNumber string   `json:"blockNumber"`
	}
	if err := json.Unmarshal(res, &logs); err != nil {
		return nil, err
	}
	out := make([]sendPacket, 0, len(logs))
	for _, l := range logs {
		// Advance the scan cursor only to blocks whose logs we actually
		// received, never to the chain head: eth_blockNumber could name a
		// block this query did not cover, silently skipping packets. The
		// last log-bearing block is re-scanned next tick (fromBlock is
		// inclusive), which is harmless -- the caller's receipt check drops
		// duplicates -- and an empty result leaves the cursor untouched.
		if bn, err := strconv.ParseUint(strings.TrimPrefix(l.BlockNumber, "0x"), 16, 64); err == nil && bn > b.lastScanned {
			b.lastScanned = bn
		}
		if len(l.Topics) < 3 || !strings.EqualFold(l.Topics[1], clientTopic) {
			continue
		}
		seq, err := strconv.ParseUint(strings.TrimPrefix(l.Topics[2], "0x"), 16, 64)
		if err != nil {
			continue
		}
		out = append(out, sendPacket{sequence: seq, txHash: l.TxHash})
	}
	return out, nil
}

// packetReceived reports whether a receipt already exists on Besu, so a restart
// does not redeliver.
func (b *besuClient) packetReceived(ctx context.Context, router, clientID string, seq uint64) (bool, error) {
	out, err := run(ctx, "cast", "call", "-r", b.rpc, router,
		"getCommitment(bytes32)(bytes32)", receiptCommitmentKey(clientID, seq))
	if err != nil {
		// Fail CLOSED: an unreachable node must not be read as "not yet
		// delivered", which would redeliver on every tick.
		return false, fmt.Errorf("receipt check failed, refusing to assume: %w", err)
	}
	return !strings.Contains(out, "0x0000000000000000000000000000000000000000000000000000000000000000"), nil
}

func (b *besuClient) send(ctx context.Context, pk, to, sig string, arg []byte) error {
	_, err := run(ctx, "cast", "send", "-r", b.rpc, "--private-key", pk, to, sig, "0x"+hex.EncodeToString(arg))
	return err
}

func (b *besuClient) recvPacket(ctx context.Context, pk, router, tuple string, proof []byte, height uint64) error {
	arg := fmt.Sprintf("(%s,0x%s,(0,%d))", tuple, hex.EncodeToString(proof), height)
	_, err := run(ctx, "cast", "send", "-r", b.rpc, "--private-key", pk, router,
		"recvPacket(((uint64,string,string,uint64,(string,string,string,string,bytes)[]),bytes,(uint64,uint64)))", arg)
	return err
}

type cbdcRPC struct{ rpc string }

func (c *cbdcRPC) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.rpc+path, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *cbdcRPC) latestHeight(ctx context.Context) (uint64, error) {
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
	return strconv.ParseUint(out.Result.SyncInfo.LatestBlockHeight, 10, 64)
}

type txSearch struct {
	Result struct {
		Txs []struct {
			Hash     string `json:"hash"`
			TxResult struct {
				Events []struct {
					Type       string `json:"type"`
					Attributes []struct {
						Key   string `json:"key"`
						Value string `json:"value"`
					} `json:"attributes"`
				} `json:"events"`
			} `json:"tx_result"`
		} `json:"txs"`
		// total_count is a STRING in CometBFT's JSON, not a number.
		TotalCount string `json:"total_count"`
	} `json:"result"`
}

func (c *cbdcRPC) sendEvents(ctx context.Context, clientID string) (map[uint64]string, error) {
	// tx_search caps per_page at 100 and serves page 1 by default, so a single
	// query silently truncates once the chain has more than 100 matching txs:
	// packets past the cap would never be relayed, funds staying escrowed with
	// nothing logged. Page through until total_count txs are accounted for.
	const perPage = 100
	res := map[uint64]string{}
	fetched := 0
	for page := 1; ; page++ {
		q := url.Values{}
		q.Set("query", fmt.Sprintf("\"send_packet.packet_source_client='%s'\"", clientID))
		q.Set("per_page", strconv.Itoa(perPage))
		q.Set("page", strconv.Itoa(page))
		var out txSearch
		if err := c.get(ctx, "/tx_search?"+q.Encode(), &out); err != nil {
			return nil, err
		}
		for _, tx := range out.Result.Txs {
			for _, ev := range tx.TxResult.Events {
				if ev.Type != "send_packet" {
					continue
				}
				var seq uint64
				var pkt string
				for _, a := range ev.Attributes {
					switch a.Key {
					case "packet_sequence":
						seq, _ = strconv.ParseUint(a.Value, 10, 64)
					case "encoded_packet_hex":
						pkt = a.Value
					}
				}
				if seq != 0 && pkt != "" {
					res[seq] = pkt
				}
			}
		}
		fetched += len(out.Result.Txs)
		total, err := strconv.Atoi(out.Result.TotalCount)
		if err != nil {
			return nil, fmt.Errorf("tx_search total_count %q: %w", out.Result.TotalCount, err)
		}
		// A short or empty page also terminates: trusting total_count alone
		// would spin forever against a server that misreports it high.
		if fetched >= total || len(out.Result.Txs) < perPage {
			break
		}
	}
	return res, nil
}

// allSentSequences returns EVERY sequence this client has ever sent, not a
// "pending" set: nothing here filters against outstanding commitments, and on
// this rig acks are never relayed so commitments never clear anyway. The
// caller's receipt check is what separates delivered from undelivered -- the
// honest name keeps the monotonic growth from reading like a filtering bug.
func (c *cbdcRPC) allSentSequences(ctx context.Context, clientID string) ([]uint64, error) {
	evs, err := c.sendEvents(ctx, clientID)
	if err != nil {
		return nil, err
	}
	out := make([]uint64, 0, len(evs))
	for seq := range evs {
		out = append(out, seq)
	}
	return out, nil
}

func (c *cbdcRPC) packetHex(ctx context.Context, clientID string, seq uint64) (string, error) {
	evs, err := c.sendEvents(ctx, clientID)
	if err != nil {
		return "", err
	}
	p, ok := evs[seq]
	if !ok {
		return "", fmt.Errorf("no send_packet event for sequence %d", seq)
	}
	return p, nil
}

// packetReceived checks the receipt on cbdc-node so restarts do not redeliver.
func (c *cbdcRPC) packetReceived(ctx context.Context, clientID string, seq uint64) (bool, error) {
	path := receiptPath(clientID, seq)
	q := url.Values{}
	q.Set("path", `"store/ibc/key"`)
	q.Set("data", "0x"+hex.EncodeToString(path))
	var out struct {
		Result struct {
			Response struct {
				Value string `json:"value"`
			} `json:"response"`
		} `json:"result"`
	}
	if err := c.get(ctx, "/abci_query?"+q.Encode(), &out); err != nil {
		return false, err
	}
	return out.Result.Response.Value != "", nil
}

// receiptPath is clientID || 0x02 || be64(seq) -- kind 2 is the receipt.
func receiptPath(clientID string, seq uint64) []byte {
	p := append([]byte(clientID), 0x02)
	var be [8]byte
	for i := 0; i < 8; i++ {
		be[7-i] = byte(seq >> (8 * i))
	}
	return append(p, be[:]...)
}

// receiptCommitmentKey is what ICS26Router.getCommitment expects: the KECCAK256
// of the receipt path, not the path itself. Passing the raw path returns zero
// for every packet, which silently turns the "already delivered?" check into
// "always redeliver" -- the defect this replaces. Redelivery was caught only by
// IBC's own replay protection, which is not a design.
func receiptCommitmentKey(clientID string, seq uint64) string {
	return crypto.Keccak256Hash(receiptPath(clientID, seq)).Hex()
}

// solidityTuple converts a protobuf packet into the tuple cast needs, using the
// same packetconv the manual runs used.
func solidityTuple(packetHex string) (string, error) {
	out, err := run(context.Background(), "go", "run", "./cmd/packetconv", "-to-solidity", packetHex)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1]), nil
}

// relayInbound proves a Besu packet and delivers it on cbdc-node. qbftrelay
// emits an UNSIGNED tx; cbdcd signs it. This daemon never holds the key.
func (d *driver) relayInbound(ctx context.Context, p sendPacket) error {
	conv, err := run(ctx, "go", "run", "./cmd/packetconv", "-besu-rpc", d.cfg.besuRPC, "-tx", p.txHash)
	if err != nil {
		return fmt.Errorf("packetconv: %w", err)
	}
	var pkt string
	for _, line := range strings.Split(conv, "\n") {
		if strings.HasPrefix(line, "packet-hex") {
			pkt = strings.TrimSpace(strings.TrimPrefix(line, "packet-hex"))
		}
	}
	if pkt == "" {
		return fmt.Errorf("no packet-hex in packetconv output")
	}

	trusted, err := d.cbdcClientHeight(ctx)
	if err != nil {
		return err
	}
	head, err := d.besu.call(ctx, "eth_blockNumber", []any{})
	if err != nil {
		return err
	}
	var hexHead string
	_ = json.Unmarshal(head, &hexHead)
	target, _ := strconv.ParseUint(strings.TrimPrefix(hexHead, "0x"), 16, 64)

	// alice's key gets applied to whatever sits at the unsigned path, so it
	// must not be a predictable name in world-writable /tmp -- a local user
	// could pre-create a symlink or swap the file between write and sign. A
	// fresh 0700 dir per invocation closes that.
	dir, err := os.MkdirTemp("", "corridord-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	unsigned := filepath.Join(dir, fmt.Sprintf("recv-%d.json", p.sequence))
	if _, err := run(ctx, "go", "run", "./cmd/qbftrelay",
		"-besu-rpc", d.cfg.besuRPC, "-contract", d.cfg.router, "-client-id", d.cfg.cbdcCli,
		"-packet-hex", pkt, "-trusted-height", strconv.FormatUint(trusted, 10),
		"-target-height", strconv.FormatUint(target, 10),
		"-evm-chain-id", strconv.FormatUint(d.cfg.evmChain, 10),
		"-signer", d.cfg.signer, "-out", unsigned); err != nil {
		return fmt.Errorf("qbftrelay: %w", err)
	}

	signed := unsigned + ".signed"
	if _, err := run(ctx, "./bin/cbdcd", "--home", d.cfg.cbdcHome, "tx", "sign", unsigned,
		"--from", d.cfg.keyName, "--keyring-backend", "test", "--chain-id", d.cfg.cbdcChain,
		"--output-document", signed); err != nil {
		return fmt.Errorf("sign: %w", err)
	}
	out, err := run(ctx, "./bin/cbdcd", "--home", d.cfg.cbdcHome, "tx", "broadcast", signed, "--output", "json")
	if err != nil {
		return fmt.Errorf("broadcast: %w", err)
	}
	if strings.Contains(out, "\"code\":0") {
		return nil
	}
	return fmt.Errorf("broadcast rejected: %s", strings.TrimSpace(out))
}

func (d *driver) cbdcClientHeight(ctx context.Context) (uint64, error) {
	out, err := run(ctx, "./bin/cbdcd", "--home", d.cfg.cbdcHome, "q", "ibc", "client", "state", d.cfg.cbdcCli, "--output", "json")
	if err != nil {
		return 0, err
	}
	var st struct {
		ClientState struct {
			LatestHeight any `json:"latest_height"`
		} `json:"client_state"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return 0, err
	}
	switch v := st.ClientState.LatestHeight.(type) {
	case string:
		return strconv.ParseUint(v, 10, 64)
	case float64:
		return uint64(v), nil
	}
	return 0, fmt.Errorf("cannot read client height")
}
