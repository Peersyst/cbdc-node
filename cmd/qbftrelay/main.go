// Command qbftrelay builds the transaction that delivers a packet from a
// Besu/QBFT chain to cbdc-node.
//
// It does three things in one shot: read the counterparty chain, assemble the
// client updates needed to reach the height the packet was committed at, and prove
// the commitment out of the IBC contract's storage. The result is an *unsigned*
// transaction, signed and broadcast by the chain's own tooling.
//
// That split is deliberate (DEC-7). This tool constructs proofs; it does not sign,
// hold keys, watch events, retry, or keep state. Whoever operates the corridor runs
// it — this is the capability, not the service.
//
// Usage:
//
//	qbftrelay --besu-rpc http://127.0.0.1:8645 --client-id qbft-0 \
//	          --contract 0x... --trusted-height 100 \
//	          --packet-hex <hex> --signer <bech32> --out unsigned.json
//
// Then sign and broadcast with cbdcd:
//
//	cbdcd tx sign unsigned.json --from alice ... --output-document signed.json
//	cbdcd tx broadcast signed.json ...
package main

import (
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"os"

	"github.com/ethereum/go-ethereum/common"

	sdk "github.com/cosmos/cosmos-sdk/types"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"

	"github.com/peersyst/cbdc-node/app"
	"github.com/peersyst/cbdc-node/x/qbftclient"
	"github.com/peersyst/cbdc-node/x/qbftclient/prover"
	"github.com/peersyst/cbdc-node/x/qbftclient/prover/besu"
	"github.com/peersyst/cbdc-node/x/qbftclient/prover/msgs"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

func main() {
	var (
		besuRPC     = flag.String("besu-rpc", "http://127.0.0.1:8645", "counterparty Besu JSON-RPC endpoint")
		clientID    = flag.String("client-id", "", "QBFT client id on cbdc-node to update")
		contract    = flag.String("contract", "", "IBC contract address on the counterparty")
		trustedAt   = flag.Uint64("trusted-height", 0, "height the QBFT client has already verified")
		targetAt    = flag.Uint64("target-height", 0, "height to prove the packet at; 0 means the packet's own height is unknown, so this is required")
		packetHex   = flag.String("packet-hex", "", "encoded packet from the counterparty's send event")
		timeoutMode = flag.Bool("as-timeout", false, "build a MsgTimeout instead of a MsgRecvPacket. NB: not named -timeout, which the testing package already registers as a duration in any binary that links it: proves the packet receipt is ABSENT on the counterparty, which refunds the escrow on this chain")
		ackMode     = flag.Bool("as-ack", false, "build a MsgAcknowledgement instead of a MsgRecvPacket: proves the counterparty wrote an ack for a packet THIS chain sent, which clears the commitment here (and refunds on an error ack)")
		ackHex      = flag.String("ack-hex", "", "raw application acknowledgement bytes (hex), i.e. one element of the counterparty WriteAcknowledgement event's acknowledgements array -- NOT the protobuf Acknowledgement wrapper; required with -as-ack")
		signer      = flag.String("signer", "", "bech32 address that will sign on cbdc-node")
		evmChain    = flag.Uint64("evm-chain-id", 1449999, "cbdc-node EVM chain id, for the tx encoding config")
		gasLimit    = flag.Uint64("gas", 2_000_000, "gas limit for the generated tx")
		out         = flag.String("out", "unsigned.json", "file to write the unsigned tx to")
	)
	flag.Parse()

	if *clientID == "" || *contract == "" || *packetHex == "" || *signer == "" || *trustedAt == 0 || *targetAt == 0 {
		fmt.Fprintln(os.Stderr, "client-id, contract, trusted-height, target-height, packet-hex and signer are all required")
		flag.Usage()
		os.Exit(2)
	}
	if *timeoutMode && *ackMode {
		fmt.Fprintln(os.Stderr, "-as-timeout and -as-ack are mutually exclusive: a packet is either refunded or acknowledged, never both")
		os.Exit(2)
	}
	if *ackMode && *ackHex == "" {
		fmt.Fprintln(os.Stderr, "-as-ack requires -ack-hex (the raw app acknowledgement from the counterparty's WriteAcknowledgement event)")
		os.Exit(2)
	}

	cfg := config{
		besuRPC:  *besuRPC,
		clientID: *clientID,
		contract: common.HexToAddress(*contract),
		trusted:  *trustedAt,
		target:   *targetAt,
		signer:   *signer,
		evmChain: *evmChain,
		gasLimit: *gasLimit,
		out:      *out,
		timeout:  *timeoutMode,
		ack:      *ackMode,
		ackHex:   *ackHex,
	}

	if err := run(context.Background(), cfg, *packetHex); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

type config struct {
	besuRPC  string
	clientID string
	contract common.Address
	trusted  uint64
	target   uint64
	signer   string
	evmChain uint64
	gasLimit uint64
	out      string
	timeout  bool
	ack      bool
	ackHex   string
}

func run(ctx context.Context, cfg config, packetHex string) error {
	encCfg := app.MakeEncodingConfig(cfg.evmChain)
	// MakeEncodingConfig wires the EVM interfaces only, so the IBC v2 messages and
	// the QBFT client types both have to be registered before the tx can be packed.
	channeltypesv2.RegisterInterfaces(encCfg.InterfaceRegistry)
	clienttypes.RegisterInterfaces(encCfg.InterfaceRegistry)
	qbftclient.RegisterInterfaces(encCfg.InterfaceRegistry)

	packetBz, err := hex.DecodeString(packetHex)
	if err != nil {
		return fmt.Errorf("decode packet hex: %w", err)
	}
	var packet channeltypesv2.Packet
	if err := packet.Unmarshal(packetBz); err != nil {
		return fmt.Errorf("unmarshal packet: %w", err)
	}

	chain, err := besu.Dial(ctx, cfg.besuRPC)
	if err != nil {
		return err
	}
	defer chain.Close()

	// The set the client trusts is the set carried by the header it last verified,
	// so it is read from the counterparty rather than passed in — one fewer flag to
	// get wrong, and it cannot disagree with the chain.
	trustedHeader, err := chain.HeaderByNumber(ctx, cfg.trusted)
	if err != nil {
		return err
	}
	trustedSet, err := types.HeaderValidators(trustedHeader)
	if err != nil {
		return err
	}

	p := prover.New(chain, cfg.contract)

	headers, err := p.UpdateChain(ctx, trustedSet, cfg.trusted, cfg.target)
	if err != nil {
		return err
	}
	updates, err := msgs.UpdateClientChain(cfg.clientID, headers, cfg.signer)
	if err != nil {
		return err
	}

	// Three message kinds, three proofs. A receive proves the commitment is PRESENT
	// in the counterparty's store; a timeout proves the receipt is ABSENT, which is
	// what entitles this chain to refund its own escrow; an ack proves the
	// acknowledgement is PRESENT, which clears this chain's commitment for a packet
	// the counterparty received. Receipt and ack are both keyed by the packet's
	// DESTINATION client, because that is the store they were written into.
	var (
		proof *types.StorageProof
		final sdk.Msg
	)
	switch {
	case cfg.timeout:
		proof, err = p.PacketReceiptProof(ctx, packet.DestinationClient, packet.Sequence, cfg.target)
		if err != nil {
			return err
		}
		final, err = msgs.Timeout(encCfg.Codec, packet, proof, cfg.target, cfg.signer)
	case cfg.ack:
		ackBz, decErr := hex.DecodeString(cfg.ackHex)
		if decErr != nil {
			return fmt.Errorf("decode ack hex: %w", decErr)
		}
		proof, err = p.PacketAckProof(ctx, packet.DestinationClient, packet.Sequence, cfg.target)
		if err != nil {
			return err
		}
		// The wire form is the RAW app ack; ibc-go recomputes the commitment
		// (sha256(0x02 || sha256(ack))) itself and checks the proof against it,
		// so a wrong ack fails verification rather than clearing the commitment.
		ack := channeltypesv2.Acknowledgement{AppAcknowledgements: [][]byte{ackBz}}
		final, err = msgs.Acknowledgement(encCfg.Codec, packet, ack, proof, cfg.target, cfg.signer)
	default:
		proof, err = p.PacketCommitmentProof(ctx, packet.SourceClient, packet.Sequence, cfg.target)
		if err != nil {
			return err
		}
		final, err = msgs.RecvPacket(encCfg.Codec, packet, proof, cfg.target, cfg.signer)
	}
	recv := final
	if err != nil {
		return err
	}

	// The updates must precede the receive in the same transaction: the proof is
	// verified against the consensus state the last update writes.
	all := append(append([]sdk.Msg{}, updates...), recv)

	txBuilder := encCfg.TxConfig.NewTxBuilder()
	if err := txBuilder.SetMsgs(all...); err != nil {
		return fmt.Errorf("set msgs: %w", err)
	}
	txBuilder.SetGasLimit(cfg.gasLimit)

	bz, err := encCfg.TxConfig.TxJSONEncoder()(txBuilder.GetTx())
	if err != nil {
		return fmt.Errorf("encode tx: %w", err)
	}
	if err := os.WriteFile(cfg.out, bz, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", cfg.out, err)
	}

	fmt.Printf("packet       %s -> %s seq %d\n", packet.SourceClient, packet.DestinationClient, packet.Sequence)
	fmt.Printf("client       %s, %d -> %d\n", cfg.clientID, cfg.trusted, cfg.target)
	if len(headers) > 1 {
		fmt.Printf("updates      %d headers (the validator set changed in this range)\n", len(headers))
	} else {
		fmt.Printf("updates      1 header\n")
	}
	fmt.Printf("wrote unsigned tx to %s\n", cfg.out)
	return nil
}
