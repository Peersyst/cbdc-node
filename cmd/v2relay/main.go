// Command v2relay builds an IBC v2 packet-receive transaction from a Cosmos
// source chain: it queries the packet commitment proof and emits an *unsigned*
// MsgRecvPacket, which is then signed with cbdc-node's own keyring.
//
// That split -- proof construction here, signing by the chain's own tooling --
// is the same architecture the upstream Eureka proof-api uses, and it is the
// shape the QBFT proof constructor follows for the Besu source leg (DEC-7).
//
// Scope: Cosmos source only. Proofs are ABCI queries verified through ICS-23,
// so this tool cannot produce the Ethereum Merkle-Patricia proofs a Besu source
// leg needs -- see x/qbftclient/types for that half.
//
// Status: retained as a manual break-glass tool. It is one-shot -- no event
// loop, no ack or timeout legs, no retries.
//
// Two constraints cited by earlier versions of this comment were retired on
// 2026-07-27 and no longer apply: cosmos/ibc-relayer's production license bar
// (a commercial license was adopted) and its inability to sign eth_secp256k1
// (the chain also accepts plain cosmos secp256k1 service accounts).
//
// Light clients are shared between IBC v1 and v2, so client creation and the
// client updates this proof is verified against can still be handled by Hermes.
//
// Usage:
//
//	v2relay --src-rpc http://127.0.0.1:26657 --src-client 07-tendermint-0 \
//	        --sequence 1 --packet-hex <hex> --signer <bech32> --out unsigned.json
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

	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"

	"github.com/peersyst/cbdc-node/app"
	cosmosprover "github.com/peersyst/cbdc-node/x/qbftclient/prover/cosmos"
)

func main() {
	var (
		srcRPC    = flag.String("src-rpc", "http://127.0.0.1:26657", "source chain CometBFT RPC")
		srcClient = flag.String("src-client", "", "source client id the packet was sent on")
		sequence  = flag.Uint64("sequence", 0, "packet sequence")
		packetHex = flag.String("packet-hex", "", "encoded_packet_hex from the send_packet event")
		signer    = flag.String("signer", "", "bech32 address that will sign on the destination chain")
		evmChain  = flag.Uint64("evm-chain-id", 1449998, "destination EVM chain id (parsed from its cosmos chain id)")
		gasLimit  = flag.Uint64("gas", 1_500_000, "gas limit for the generated tx")
		qHeight   = flag.Int64("query-height", 0, "source height to prove against; 0 means latest-1. Must be below the destination client's latest height")
		out       = flag.String("out", "unsigned.json", "file to write the unsigned tx to")
	)
	flag.Parse()

	if *srcClient == "" || *sequence == 0 || *packetHex == "" || *signer == "" {
		fmt.Fprintln(os.Stderr, "src-client, sequence, packet-hex and signer are all required")
		flag.Usage()
		os.Exit(2)
	}

	if err := run(*srcRPC, *srcClient, *sequence, *packetHex, *signer, *evmChain, *gasLimit, *qHeight, *out); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(srcRPC, srcClient string, sequence uint64, packetHex, signer string, evmChainID, gasLimit uint64, qHeight int64, out string) error {
	encCfg := app.MakeEncodingConfig(evmChainID)
	// MakeEncodingConfig wires the EVM interfaces only, so the IBC v2 channel
	// messages have to be registered before MsgRecvPacket can be packed into a tx.
	channeltypesv2.RegisterInterfaces(encCfg.InterfaceRegistry)

	// The packet comes straight off the send_packet event, so it does not have
	// to be reconstructed field by field.
	packetBz, err := hex.DecodeString(packetHex)
	if err != nil {
		return fmt.Errorf("decode packet hex: %w", err)
	}
	var packet channeltypesv2.Packet
	if err := packet.Unmarshal(packetBz); err != nil {
		return fmt.Errorf("unmarshal v2 packet: %w", err)
	}

	// The client and sequence are carried by the packet as well as by the flags.
	// If they disagree the commitment lookup below uses the packet, so we would
	// prove one packet and submit another -- rejected on chain, after the operator
	// has already paid for the round trip. Fail here instead.
	if packet.SourceClient != srcClient || packet.Sequence != sequence {
		return fmt.Errorf("flags disagree with the packet: --src-client=%s --sequence=%d, but the packet is %s sequence %d",
			srcClient, sequence, packet.SourceClient, packet.Sequence)
	}

	cli, err := rpchttp.New(srcRPC, "/websocket")
	if err != nil {
		return fmt.Errorf("connect to source rpc: %w", err)
	}
	ctx := context.Background()

	status, err := cli.Status(ctx)
	if err != nil {
		return fmt.Errorf("query source status: %w", err)
	}

	prover := cosmosprover.New(cli, encCfg.Codec, status.NodeInfo.Network)

	queryHeight := qHeight
	if queryHeight == 0 {
		if queryHeight, err = prover.SettledHeight(ctx); err != nil {
			return err
		}
	}

	proven, err := prover.PacketCommitment(ctx, packet, queryHeight)
	if err != nil {
		return err
	}
	proof, proofHeight := proven.Proof, proven.Height

	msg := channeltypesv2.NewMsgRecvPacket(packet, proof, proofHeight, signer)

	txBuilder := encCfg.TxConfig.NewTxBuilder()
	if err := txBuilder.SetMsgs(msg); err != nil {
		return fmt.Errorf("set msgs: %w", err)
	}
	txBuilder.SetGasLimit(gasLimit)

	bz, err := encCfg.TxConfig.TxJSONEncoder()(txBuilder.GetTx())
	if err != nil {
		return fmt.Errorf("encode tx: %w", err)
	}
	if err := os.WriteFile(out, bz, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", out, err)
	}

	fmt.Printf("packet      %s -> %s seq %d\n", packet.SourceClient, packet.DestinationClient, packet.Sequence)
	fmt.Printf("proofHeight %s\n", proofHeight)
	fmt.Printf("wrote unsigned MsgRecvPacket to %s\n", out)
	return nil
}
