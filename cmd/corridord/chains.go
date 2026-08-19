package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/crypto"
)

// Both clients shell out to cast/hnld for anything that signs or proves.
// That is deliberate: this daemon owns orchestration, not custody, and the
// proving tools are the ones already exercised against the live rig.

type besuClient struct {
	rpc string

	// lastScanned is the last block the SendPacket scan covered. Subsequent
	// eth_getLogs queries start here instead of 0, so the scan window stops
	// growing with chain length.
	lastScanned uint64
	// ackScanned is the same cursor for WriteAcknowledgement logs. Separate
	// from lastScanned because the two scans advance at different rates, and
	// sharing one cursor would let whichever runs first skip the other's logs.
	ackScanned uint64
}

type sendPacket struct {
	sequence uint64
	txHash   string
}

// besuLogsMaxRange caps each eth_getLogs window. Besu enforces an RPC block
// range limit (5000 by default) and rejects the WHOLE query above it, so a
// cursor still at 0 -- every fresh start on a chain older than the limit --
// would error on every tick forever: no inbound packets, no outbound acks,
// escrows stranded. Chunking keeps each query legal no matter how far behind
// the cursor is.
const besuLogsMaxRange = 4000

type rawLog struct {
	Topics      []string `json:"topics"`
	Data        string   `json:"data"`
	TxHash      string   `json:"transactionHash"`
	BlockNumber string   `json:"blockNumber"`
}

// logsSince pages eth_getLogs for topic0 on address from block `from` to the
// current head in besuLogsMaxRange windows. It returns the logs plus the last
// block the scan covered: every window names an explicit numeric toBlock the
// node answered for, so unlike "latest" the caller may safely resume from
// there. On ANY error nothing is returned and the cursor value passed in is
// handed back -- advancing past a window whose logs the caller never
// processed would drop those packets permanently.
func (b *besuClient) logsSince(ctx context.Context, address, topic0 string, from uint64) ([]rawLog, uint64, error) {
	headRaw, err := b.call(ctx, "eth_blockNumber", []any{})
	if err != nil {
		return nil, from, err
	}
	var headHex string
	if err := json.Unmarshal(headRaw, &headHex); err != nil {
		return nil, from, err
	}
	head, err := strconv.ParseUint(strings.TrimPrefix(headHex, "0x"), 16, 64)
	if err != nil {
		return nil, from, fmt.Errorf("eth_blockNumber %q: %w", headHex, err)
	}
	var out []rawLog
	for start := from; start <= head; start += besuLogsMaxRange {
		end := start + besuLogsMaxRange - 1
		if end > head {
			end = head
		}
		res, err := b.call(ctx, "eth_getLogs", []any{map[string]any{
			"address": address, "fromBlock": fmt.Sprintf("0x%x", start), "toBlock": fmt.Sprintf("0x%x", end), "topics": []any{topic0},
		}})
		if err != nil {
			return nil, from, err
		}
		var logs []rawLog
		if err := json.Unmarshal(res, &logs); err != nil {
			return nil, from, err
		}
		out = append(out, logs...)
	}
	if head > from {
		from = head
	}
	return out, from, nil
}

type writeAck struct {
	sequence uint64
	ack      []byte // the RAW app acknowledgement, exactly as ackPacket wants it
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
	// The cursor advances to the last block logsSince covered; block `covered`
	// itself is re-scanned next tick (fromBlock is inclusive), which is
	// harmless -- the caller's receipt check drops duplicates.
	logs, covered, err := b.logsSince(ctx, router, topic, b.lastScanned)
	if err != nil {
		return nil, err
	}
	b.lastScanned = covered
	out := make([]sendPacket, 0, len(logs))
	for _, l := range logs {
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

// writeAckDataArgs decodes the non-indexed payload of WriteAcknowledgement:
// (Packet packet, bytes[] acknowledgements). The packet tuple is decoded only
// because abi offsets require it; what the corridor needs is the RAW app ack,
// which is what ackPacket wants back -- NOT the protobuf wrapper cbdc-node
// events carry.
var (
	besuPacketTupleTy, _ = abi.NewType("tuple", "", []abi.ArgumentMarshaling{
		{Name: "sequence", Type: "uint64"},
		{Name: "sourceClient", Type: "string"},
		{Name: "destClient", Type: "string"},
		{Name: "timeoutTimestamp", Type: "uint64"},
		{Name: "payloads", Type: "tuple[]", Components: []abi.ArgumentMarshaling{
			{Name: "sourcePort", Type: "string"},
			{Name: "destPort", Type: "string"},
			{Name: "version", Type: "string"},
			{Name: "encoding", Type: "string"},
			{Name: "value", Type: "bytes"},
		}},
	})
	bytesArrTy, _    = abi.NewType("bytes[]", "", nil)
	writeAckDataArgs = abi.Arguments{{Type: besuPacketTupleTy}, {Type: bytesArrTy}}
)

// writeAcks lists WriteAcknowledgement events for packets this chain received
// on clientID -- each one is an ack cbdc-node is still waiting for.
func (b *besuClient) writeAcks(ctx context.Context, router, clientID string) ([]writeAck, error) {
	// Derived at runtime rather than hardcoded like the SendPacket topic: a
	// silently wrong hash here would just mean "no acks, ever", which looks
	// exactly like a quiet corridor.
	topic := crypto.Keccak256Hash([]byte(
		"WriteAcknowledgement(string,uint256,(uint64,string,string,uint64,(string,string,string,string,bytes)[]),bytes[])",
	)).Hex()
	clientTopic := crypto.Keccak256Hash([]byte(clientID)).Hex()
	// Cursor discipline mirrors sendPackets: advance to the last block the
	// chunked scan covered, re-scanning that block next tick.
	logs, covered, err := b.logsSince(ctx, router, topic, b.ackScanned)
	if err != nil {
		return nil, err
	}
	b.ackScanned = covered
	out := make([]writeAck, 0, len(logs))
	for _, l := range logs {
		if len(l.Topics) < 3 || !strings.EqualFold(l.Topics[1], clientTopic) {
			continue
		}
		seq, err := strconv.ParseUint(strings.TrimPrefix(l.Topics[2], "0x"), 16, 64)
		if err != nil {
			continue
		}
		data, err := hex.DecodeString(strings.TrimPrefix(l.Data, "0x"))
		if err != nil {
			return nil, fmt.Errorf("ack event for seq %d: bad data hex: %w", seq, err)
		}
		// A decode failure is an error, not a skip: skipping would silently
		// strand this packet's commitment on cbdc-node forever.
		vals, err := writeAckDataArgs.Unpack(data)
		if err != nil {
			return nil, fmt.Errorf("ack event for seq %d: decode: %w", seq, err)
		}
		acks, ok := vals[1].([][]byte)
		if !ok || len(acks) != 1 {
			return nil, fmt.Errorf("ack event for seq %d: expected exactly 1 ack (single-payload rig), got %d", seq, len(acks))
		}
		out = append(out, writeAck{sequence: seq, ack: acks[0]})
	}
	return out, nil
}

// packetReceived reports whether a receipt already exists on Besu, so a restart
// does not redeliver.
func (b *besuClient) packetReceived(ctx context.Context, router, clientID string, seq uint64) (bool, error) {
	return b.commitmentSet(ctx, router, receiptCommitmentKey(clientID, seq))
}

// commitmentSet reports whether the router holds ANY value under a commitment
// key (receipt, send commitment -- the store is shared).
func (b *besuClient) commitmentSet(ctx context.Context, router, key string) (bool, error) {
	out, err := run(ctx, "cast", "call", "-r", b.rpc, router,
		"getCommitment(bytes32)(bytes32)", key)
	if err != nil {
		// Fail CLOSED: an unreachable node must not be read as "not set", which
		// for a receipt would redeliver every tick and for a send commitment
		// would mark the ack relayed when it was not.
		return false, fmt.Errorf("commitment check failed, refusing to assume: %w", err)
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

// ackPacket delivers a cbdc-node acknowledgement to the router, which clears
// the send commitment -- the step whose absence left escrow commitments set
// for packets cbdc-node had long since received and acknowledged.
func (b *besuClient) ackPacket(ctx context.Context, pk, router, tuple string, ack, proof []byte, height uint64) error {
	arg := fmt.Sprintf("(%s,0x%s,0x%s,(0,%d))", tuple, hex.EncodeToString(ack), hex.EncodeToString(proof), height)
	_, err := run(ctx, "cast", "send", "-r", b.rpc, "--private-key", pk, router,
		"ackPacket(((uint64,string,string,uint64,(string,string,string,string,bytes)[]),bytes,bytes,(uint64,uint64)))", arg)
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
	if resp.StatusCode != http.StatusOK {
		// CometBFT serves JSON-RPC errors as non-200 with a JSON body whose
		// fields decode into `out` as zero values -- exactly the shape a
		// legitimate empty result has. Refuse here so no caller can read an
		// error as an answer. Capped read, same as askAttestor.
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		return fmt.Errorf("GET %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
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

type searchedTx struct {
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
}

type txSearch struct {
	Result struct {
		Txs []searchedTx `json:"txs"`
		// total_count is a STRING in CometBFT's JSON, not a number.
		TotalCount string `json:"total_count"`
	} `json:"result"`
}

// searchTxs pages through /tx_search for query. tx_search caps per_page at 100
// and serves page 1 by default, so a single query silently truncates once the
// chain has more than 100 matching txs: packets past the cap would never be
// relayed, funds staying escrowed with nothing logged. Page through until
// total_count txs are accounted for.
func (c *cbdcRPC) searchTxs(ctx context.Context, query string) ([]searchedTx, error) {
	const perPage = 100
	var res []searchedTx
	for page := 1; ; page++ {
		q := url.Values{}
		q.Set("query", query)
		q.Set("per_page", strconv.Itoa(perPage))
		q.Set("page", strconv.Itoa(page))
		var out txSearch
		if err := c.get(ctx, "/tx_search?"+q.Encode(), &out); err != nil {
			return nil, err
		}
		res = append(res, out.Result.Txs...)
		total, err := strconv.Atoi(out.Result.TotalCount)
		if err != nil {
			return nil, fmt.Errorf("tx_search total_count %q: %w", out.Result.TotalCount, err)
		}
		// A short or empty page also terminates: trusting total_count alone
		// would spin forever against a server that misreports it high.
		if len(res) >= total || len(out.Result.Txs) < perPage {
			break
		}
	}
	return res, nil
}

func (c *cbdcRPC) sendEvents(ctx context.Context, clientID string) (map[uint64]string, error) {
	txs, err := c.searchTxs(ctx, fmt.Sprintf("\"send_packet.packet_source_client='%s'\"", clientID))
	if err != nil {
		return nil, err
	}
	res := map[uint64]string{}
	for _, tx := range txs {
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
	return res, nil
}

type ackEvent struct {
	packetHex string // protobuf packet, for the solidity tuple ackPacket needs
	ackHex    string // protobuf channeltypesv2.Acknowledgement (the WRAPPER, not the raw app ack)
}

// ackEvents returns every acknowledgement this chain has written for packets
// received on clientID -- keyed by the packet's DESTINATION client, because
// that is the id the write_acknowledgement event (and the ack store key)
// carries for inbound packets.
func (c *cbdcRPC) ackEvents(ctx context.Context, clientID string) (map[uint64]ackEvent, error) {
	txs, err := c.searchTxs(ctx, fmt.Sprintf("\"write_acknowledgement.packet_dest_client='%s'\"", clientID))
	if err != nil {
		return nil, err
	}
	res := map[uint64]ackEvent{}
	for _, tx := range txs {
		for _, ev := range tx.TxResult.Events {
			if ev.Type != "write_acknowledgement" {
				continue
			}
			var seq uint64
			var e ackEvent
			for _, a := range ev.Attributes {
				switch a.Key {
				case "packet_sequence":
					seq, _ = strconv.ParseUint(a.Value, 10, 64)
				case "encoded_packet_hex":
					e.packetHex = a.Value
				case "encoded_acknowledgement_hex":
					e.ackHex = a.Value
				}
			}
			if seq != 0 && e.packetHex != "" && e.ackHex != "" {
				res[seq] = e
			}
		}
	}
	return res, nil
}

// allSentSequences returns EVERY sequence this client has ever sent, not a
// "pending" set: nothing here filters against outstanding commitments, even
// though the ack leg now clears them. The caller's receipt check is what
// separates delivered from undelivered -- the honest name keeps the monotonic
// growth from reading like a filtering bug.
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
	return c.storeValueSet(ctx, receiptPath(clientID, seq))
}

// commitmentSet checks whether cbdc-node still holds the send commitment for
// seq. MsgAcknowledgement (and MsgTimeout) delete it, so "still set" is what
// separates acks that still need relaying from ones already delivered.
func (c *cbdcRPC) commitmentSet(ctx context.Context, clientID string, seq uint64) (bool, error) {
	return c.storeValueSet(ctx, commitmentPath(clientID, seq))
}

func (c *cbdcRPC) storeValueSet(ctx context.Context, path []byte) (bool, error) {
	q := url.Values{}
	q.Set("path", `"store/ibc/key"`)
	q.Set("data", "0x"+hex.EncodeToString(path))
	var out struct {
		Result struct {
			Response struct {
				Code  uint32 `json:"code"`
				Log   string `json:"log"`
				Value string `json:"value"`
			} `json:"response"`
		} `json:"result"`
	}
	if err := c.get(ctx, "/abci_query?"+q.Encode(), &out); err != nil {
		return false, err
	}
	if out.Result.Response.Code != 0 {
		// Fail CLOSED, mirroring besuClient.commitmentSet: a failed query must
		// not be read as "not set", which for a receipt would redeliver every
		// tick and for a send commitment would mark the packet refunded --
		// stranding its escrow silently -- when it was merely unqueried.
		return false, fmt.Errorf("abci_query failed, refusing to assume: code=%d log=%q",
			out.Result.Response.Code, out.Result.Response.Log)
	}
	return out.Result.Response.Value != "", nil
}

// receiptPath is clientID || 0x02 || be64(seq) -- kind 2 is the receipt.
func receiptPath(clientID string, seq uint64) []byte {
	return ics24Path(clientID, 0x02, seq)
}

// commitmentPath is clientID || 0x01 || be64(seq) -- kind 1 is the send
// commitment, the entry that holds the escrow until an ack or timeout clears it.
func commitmentPath(clientID string, seq uint64) []byte {
	return ics24Path(clientID, 0x01, seq)
}

func ics24Path(clientID string, kind byte, seq uint64) []byte {
	p := append([]byte(clientID), kind)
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

// sendCommitmentKey is the router storage key for an outstanding send
// commitment on Besu: keccak256 of the kind 1 path. Non-zero means the escrow
// behind that packet is still held; ackPacket clearing it is the point of the
// ack leg.
func sendCommitmentKey(clientID string, seq uint64) string {
	return crypto.Keccak256Hash(commitmentPath(clientID, seq)).Hex()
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
// emits an UNSIGNED tx; hnld signs it. This daemon never holds the key.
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
	return d.deliverToCbdc(ctx, p.sequence, pkt)
}

// deliverToCbdc proves a message out of Besu at its current head and submits it
// on cbdc-node -- the shared tail of receives and acks. extra is passed through
// to qbftrelay (e.g. -as-ack -ack-hex ...). qbftrelay emits an UNSIGNED tx;
// hnld signs it. This daemon never holds the key.
func (d *driver) deliverToCbdc(ctx context.Context, seq uint64, pktHex string, extra ...string) error {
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
	unsigned := filepath.Join(dir, fmt.Sprintf("msg-%d.json", seq))
	args := []string{
		"run", "./cmd/qbftrelay",
		"-besu-rpc", d.cfg.besuRPC, "-contract", d.cfg.router, "-client-id", d.cfg.cbdcCli,
		"-packet-hex", pktHex, "-trusted-height", strconv.FormatUint(trusted, 10),
		"-target-height", strconv.FormatUint(target, 10),
		"-evm-chain-id", strconv.FormatUint(d.cfg.evmChain, 10),
		"-signer", d.cfg.signer, "-out", unsigned,
	}
	args = append(args, extra...)
	if _, err := run(ctx, "go", args...); err != nil {
		return fmt.Errorf("qbftrelay: %w", err)
	}

	signed := unsigned + ".signed"
	if _, err := run(ctx, "./bin/hnld", "--home", d.cfg.cbdcHome, "tx", "sign", unsigned,
		"--from", d.cfg.keyName, "--keyring-backend", "test", "--chain-id", d.cfg.cbdcChain,
		"--output-document", signed); err != nil {
		return fmt.Errorf("sign: %w", err)
	}
	out, err := run(ctx, "./bin/hnld", "--home", d.cfg.cbdcHome, "tx", "broadcast", signed, "--output", "json")
	if err != nil {
		return fmt.Errorf("broadcast: %w", err)
	}
	if strings.Contains(out, "\"code\":0") {
		return nil
	}
	return fmt.Errorf("broadcast rejected: %s", strings.TrimSpace(out))
}

func (d *driver) cbdcClientHeight(ctx context.Context) (uint64, error) {
	out, err := run(ctx, "./bin/hnld", "--home", d.cfg.cbdcHome, "q", "ibc", "client", "state", d.cfg.cbdcCli, "--output", "json")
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
