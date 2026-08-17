// Command corridord drives the cbdc-node <-> Besu corridor automatically.
//
// # SCOPE, AND WHAT THIS IS NOT
//
// DEC-18 names cosmos/ibc-relayer as the corridor driver and DEC-27 puts driver
// work in v2. This is neither: it is a first-party daemon for the v1 rig, built
// because the decided path needs three components that do not exist yet -- the
// cmd/qbftproofapi shim, proof-api running cosmos-to-eth in Attested mode, and
// relay-request submission in cbdc-issuer, since cosmos/ibc-relayer has no event
// loop of its own.
//
// Treat this as a rig tool. It is not a production relayer: no persistence, no
// retry budget, no fee management, no crash-resume.
//
// # KEY CUSTODY
//
// This process holds NO attestor key. It asks the sidecar to attest, and the
// sidecar independently verifies against cbdc-node before signing. It also holds
// no cbdc-node key: the inbound leg emits an UNSIGNED tx and invokes the chain's
// own tooling to sign it, which is the boundary DEC-7 draws -- nothing we ship
// signs anything.
package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
)

type config struct {
	besuRPC   string
	cbdcRPC   string
	attestor  string
	router    string
	lightCli  string
	cbdcCli   string // qbftclient-0
	besuCli   string // client-1
	evmChain  uint64
	signer    string
	cbdcHome  string
	cbdcChain string
	keyName   string
	senderPK  string
	interval  time.Duration
}

func main() {
	cfg := config{}
	flag.StringVar(&cfg.besuRPC, "besu-rpc", "http://127.0.0.1:8645", "Besu JSON-RPC")
	flag.StringVar(&cfg.cbdcRPC, "cbdc-rpc", "http://127.0.0.1:26657", "cbdc-node Tendermint RPC")
	flag.StringVar(&cfg.attestor, "attestor", "http://127.0.0.1:8090", "attestor sidecar")
	flag.StringVar(&cfg.router, "router", "", "ICS26Router address on Besu")
	flag.StringVar(&cfg.lightCli, "light-client", "", "AttestationLightClient address on Besu")
	flag.StringVar(&cfg.cbdcCli, "cbdc-client", "qbftclient-0", "client id on cbdc-node")
	flag.StringVar(&cfg.besuCli, "besu-client", "client-1", "client id on Besu")
	flag.Uint64Var(&cfg.evmChain, "evm-chain-id", 5040000, "cbdc-node EVM chain id for tx encoding")
	flag.StringVar(&cfg.signer, "signer", "", "bech32 signer on cbdc-node")
	flag.StringVar(&cfg.cbdcHome, "cbdc-home", "", "cbdcd home directory")
	flag.StringVar(&cfg.cbdcChain, "cbdc-chain-id", "cbdc-honduras_5040000-1", "cosmos chain id")
	flag.StringVar(&cfg.keyName, "key-name", "alice", "cbdcd keyring key that signs inbound txs")
	flag.StringVar(&cfg.senderPK, "besu-key", "", "Besu private key that pays gas (holds no attestor power)")
	flag.DurationVar(&cfg.interval, "interval", 3*time.Second, "poll interval")
	flag.Parse()

	if cfg.router == "" || cfg.lightCli == "" || cfg.signer == "" || cfg.cbdcHome == "" || cfg.senderPK == "" {
		log.Fatal("required: -router -light-client -signer -cbdc-home -besu-key")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	d := &driver{
		cfg:      cfg,
		besu:     &besuClient{rpc: cfg.besuRPC},
		cbdc:     &cbdcRPC{rpc: cfg.cbdcRPC},
		doneOut:  map[uint64]bool{},
		doneIn:   map[uint64]bool{},
		ackedOut: map[uint64]bool{},
		ackedIn:  map[uint64]bool{},
		attested: map[uint64]bool{},
	}

	log.Printf("corridord: %s <-> %s", cfg.cbdcChain, cfg.besuRPC)
	log.Printf("  inbound  besu(%s) -> cbdc(%s)   via QBFT light client + MPT proof", cfg.besuCli, cfg.cbdcCli)
	log.Printf("  outbound cbdc(%s) -> besu(%s)   via attestor sidecar at %s", cfg.cbdcCli, cfg.besuCli, cfg.attestor)
	log.Printf("  holding no attestor key and no cbdc-node key")

	t := time.NewTicker(cfg.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Print("shutting down")
			return
		case <-t.C:
			d.tick(ctx)
		}
	}
}

type driver struct {
	cfg  config
	besu *besuClient
	cbdc *cbdcRPC

	doneOut  map[uint64]bool // cbdc-node sequences already delivered on Besu
	doneIn   map[uint64]bool // Besu sequences already delivered on cbdc-node
	ackedOut map[uint64]bool // cbdc-node sequences whose Besu ack reached cbdc-node
	ackedIn  map[uint64]bool // Besu sequences whose cbdc-node ack reached Besu
	attested map[uint64]bool // heights already pushed to the light client
}

// tick returns nothing on purpose: a leg failing is logged and the next tick
// retries it. There is no error a caller could act on that this has not already
// handled by continuing.
func (d *driver) tick(ctx context.Context) {
	if err := d.outbound(ctx); err != nil {
		log.Printf("outbound: %v", err)
	}
	if err := d.inbound(ctx); err != nil {
		log.Printf("inbound: %v", err)
	}
	// Acks run after deliveries: each ack pass depends on the receive the
	// packet passes just made, so ordering them this way usually closes the
	// loop within one tick instead of two.
	if err := d.ackOutbound(ctx); err != nil {
		log.Printf("ack-outbound: %v", err)
	}
	if err := d.ackInbound(ctx); err != nil {
		log.Printf("ack-inbound: %v", err)
	}
}

// outbound moves cbdc-node -> Besu. There is no proof to fetch: the sidecar
// attests, and the light client checks signatures.
func (d *driver) outbound(ctx context.Context) error {
	seqs, err := d.cbdc.allSentSequences(ctx, d.cfg.cbdcCli)
	if err != nil {
		return err
	}
	for _, seq := range seqs {
		if d.doneOut[seq] {
			continue
		}
		recvd, err := d.besu.packetReceived(ctx, d.cfg.router, d.cfg.besuCli, seq)
		if err != nil {
			// Genuinely fail closed: skip this tick rather than assume
			// "not delivered", which is the redelivery loop.
			return fmt.Errorf("receipt check for seq %d: %w", seq, err)
		}
		if recvd {
			d.doneOut[seq] = true
			continue
		}
		set, err := d.cbdc.commitmentSet(ctx, d.cfg.cbdcCli, seq)
		if err != nil {
			return fmt.Errorf("commitment check for seq %d: %w", seq, err)
		}
		if !set {
			// No receipt on Besu AND no commitment here: MsgTimeout already
			// refunded this packet. It is finished, not pending -- without
			// this check the daemon retries it every tick forever, and the
			// attestor (correctly) refuses each attempt because the
			// commitment it would attest no longer exists.
			d.doneOut[seq] = true
			continue
		}
		h, err := d.cbdc.latestHeight(ctx)
		if err != nil {
			return err
		}
		// The commitment must be visible at the height we attest.
		if err := d.advanceTo(ctx, h); err != nil {
			return err
		}
		proof, err := d.askAttestor(ctx, "/attest/packet", map[string]any{"height": h, "sequences": []uint64{seq}})
		if err != nil {
			return fmt.Errorf("attest packet %d: %w", seq, err)
		}
		packetHex, err := d.cbdc.packetHex(ctx, d.cfg.cbdcCli, seq)
		if err != nil {
			return fmt.Errorf("packet %d: %w", seq, err)
		}
		tuple, err := solidityTuple(packetHex)
		if err != nil {
			return fmt.Errorf("convert packet %d: %w", seq, err)
		}
		if err := d.besu.recvPacket(ctx, d.cfg.senderPK, d.cfg.router, tuple, proof, h); err != nil {
			return fmt.Errorf("recvPacket %d: %w", seq, err)
		}
		d.doneOut[seq] = true
		log.Printf("outbound: delivered cbdc packet seq=%d at height=%d", seq, h)
	}
	return nil
}

// advanceTo pushes a state attestation for height h to the light client once
// per height. Everything proved by attestation -- packet membership, ack
// membership, receipt absence -- verifies against the trusted timestamp at its
// proof height, so this must land first.
func (d *driver) advanceTo(ctx context.Context, h uint64) error {
	if d.attested[h] {
		return nil
	}
	proof, err := d.askAttestor(ctx, "/attest/state", map[string]any{"height": h})
	if err != nil {
		return fmt.Errorf("attest state %d: %w", h, err)
	}
	if err := d.besu.send(ctx, d.cfg.senderPK, d.cfg.lightCli, "updateClient(bytes)", proof); err != nil {
		return fmt.Errorf("updateClient %d: %w", h, err)
	}
	d.attested[h] = true
	log.Printf("light client advanced to cbdc height %d", h)
	return nil
}

// inbound moves Besu -> cbdc-node. Real MPT proofs, no attestation involved.
func (d *driver) inbound(ctx context.Context) error {
	packets, err := d.besu.sendPackets(ctx, d.cfg.router, d.cfg.besuCli)
	if err != nil {
		return err
	}
	for _, p := range packets {
		if d.doneIn[p.sequence] {
			continue
		}
		got, err := d.cbdc.packetReceived(ctx, d.cfg.cbdcCli, p.sequence)
		if err != nil {
			return fmt.Errorf("receipt check for besu seq %d: %w", p.sequence, err)
		}
		if got {
			d.doneIn[p.sequence] = true
			continue
		}
		set, err := d.besu.commitmentSet(ctx, d.cfg.router, sendCommitmentKey(d.cfg.besuCli, p.sequence))
		if err != nil {
			return fmt.Errorf("commitment check for besu seq %d: %w", p.sequence, err)
		}
		if !set {
			// Mirror of the outbound check: no receipt here and no send
			// commitment on Besu means timeoutPacket already refunded it.
			// Without this, the daemon re-submits a dead packet every tick
			// and cbdc-node rejects each with "timeout elapsed".
			d.doneIn[p.sequence] = true
			continue
		}
		if err := d.relayInbound(ctx, p); err != nil {
			return fmt.Errorf("relay besu seq %d: %w", p.sequence, err)
		}
		d.doneIn[p.sequence] = true
		log.Printf("inbound: delivered besu packet seq=%d", p.sequence)
	}
	return nil
}

// ackOutbound returns acknowledgements for cbdc->besu packets. The ack was
// written on Besu at receive time, but cbdc-node's send commitment stays set --
// with the escrow behind it -- until a MsgAcknowledgement delivers the ack
// back. Ordinary MPT proof of the ack path, same trust path as inbound.
func (d *driver) ackOutbound(ctx context.Context) error {
	acks, err := d.besu.writeAcks(ctx, d.cfg.router, d.cfg.besuCli)
	if err != nil {
		return err
	}
	for _, wa := range acks {
		if d.ackedOut[wa.sequence] {
			continue
		}
		set, err := d.cbdc.commitmentSet(ctx, d.cfg.cbdcCli, wa.sequence)
		if err != nil {
			// Fail closed: without the commitment we cannot tell whether the
			// ack is still needed, and guessing either way misbehaves.
			return fmt.Errorf("commitment check for seq %d: %w", wa.sequence, err)
		}
		if !set {
			d.ackedOut[wa.sequence] = true
			continue
		}
		pkt, err := d.cbdc.packetHex(ctx, d.cfg.cbdcCli, wa.sequence)
		if err != nil {
			return fmt.Errorf("packet %d: %w", wa.sequence, err)
		}
		if err := d.deliverToCbdc(ctx, wa.sequence, pkt, "-as-ack", "-ack-hex", hex.EncodeToString(wa.ack)); err != nil {
			return fmt.Errorf("relay ack for seq %d: %w", wa.sequence, err)
		}
		d.ackedOut[wa.sequence] = true
		log.Printf("ack-outbound: cleared cbdc commitment seq=%d", wa.sequence)
	}
	return nil
}

// ackInbound returns acknowledgements for besu->cbdc packets: cbdc-node wrote
// the ack when it received, and the send commitment on Besu -- the entry
// holding the escrow -- stays set until ackPacket sees a membership proof of
// that ack. This is the leg whose absence left Besu commitments set for
// packets cbdc-node had already received AND acknowledged.
func (d *driver) ackInbound(ctx context.Context) error {
	evs, err := d.cbdc.ackEvents(ctx, d.cfg.cbdcCli)
	if err != nil {
		return err
	}
	for seq, ev := range evs {
		if d.ackedIn[seq] {
			continue
		}
		set, err := d.besu.commitmentSet(ctx, d.cfg.router, sendCommitmentKey(d.cfg.besuCli, seq))
		if err != nil {
			return fmt.Errorf("commitment check for besu seq %d: %w", seq, err)
		}
		if !set {
			// Already acked or timed out; either way the escrow entry is gone.
			d.ackedIn[seq] = true
			continue
		}
		// The event carries the protobuf Acknowledgement WRAPPER; the router
		// expects the raw app ack and recomputes the commitment from it, so
		// submitting the wrong layer fails verification rather than clearing.
		rawAck, err := appAck(ev.ackHex)
		if err != nil {
			return fmt.Errorf("ack for seq %d: %w", seq, err)
		}
		h, err := d.cbdc.latestHeight(ctx)
		if err != nil {
			return err
		}
		// The ack must be visible at the height we attest.
		if err := d.advanceTo(ctx, h); err != nil {
			return err
		}
		proof, err := d.askAttestor(ctx, "/attest/ack", map[string]any{"height": h, "sequences": []uint64{seq}})
		if err != nil {
			return fmt.Errorf("attest ack %d: %w", seq, err)
		}
		tuple, err := solidityTuple(ev.packetHex)
		if err != nil {
			return fmt.Errorf("convert packet %d: %w", seq, err)
		}
		if err := d.besu.ackPacket(ctx, d.cfg.senderPK, d.cfg.router, tuple, rawAck, proof, h); err != nil {
			return fmt.Errorf("ackPacket %d: %w", seq, err)
		}
		d.ackedIn[seq] = true
		log.Printf("ack-inbound: cleared besu commitment seq=%d at height=%d", seq, h)
	}
	return nil
}

// appAck unwraps the protobuf Acknowledgement that cbdc-node's
// write_acknowledgement event carries into the single raw app ack
// ICS26Router.ackPacket expects. The distinction matters: the on-chain ack
// commitment hashes the raw acks, so the wrapper bytes would never verify.
func appAck(ackHex string) ([]byte, error) {
	raw, err := hex.DecodeString(ackHex)
	if err != nil {
		return nil, fmt.Errorf("bad ack hex: %w", err)
	}
	var ack channeltypesv2.Acknowledgement
	if err := ack.Unmarshal(raw); err != nil {
		return nil, fmt.Errorf("unmarshal acknowledgement: %w", err)
	}
	if len(ack.AppAcknowledgements) != 1 {
		return nil, fmt.Errorf("expected exactly 1 app ack (single-payload rig), got %d", len(ack.AppAcknowledgements))
	}
	return ack.AppAcknowledgements[0], nil
}

func (d *driver) askAttestor(ctx context.Context, path string, body map[string]any) ([]byte, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.attestor+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// io.ReadAll, not a single Read: a bare Read returns whatever one
		// chunk happens to hold, so a refusal explaining WHY the attestor
		// declined could be truncated to nothing useful. Capped so a
		// misbehaving endpoint cannot stream unboundedly.
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		return nil, fmt.Errorf("attestor refused (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out struct {
		Proof string `json:"proof"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return hex.DecodeString(strings.TrimPrefix(out.Proof, "0x"))
}

// run shells out. Used for the two operations this daemon deliberately does not
// own: building the MPT proof (qbftrelay) and signing on cbdc-node (cbdcd).
func run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}
