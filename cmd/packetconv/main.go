// Command packetconv translates a solidity-ibc-eureka SendPacket event into the
// protobuf channeltypesv2.Packet that cbdc-node's MsgRecvPacket carries.
//
// It exists to answer one question the rig has to settle before a packet can
// cross: do the Solidity and Go packet-commitment encodings agree byte for byte?
// The commitment sitting in Besu storage was computed by ICS24Host; the one
// cbdc-node checks the proof against is computed by channeltypesv2.CommitPacket.
// If they differ by a single byte the corridor cannot work, and nothing else in
// the stack would tell you why.
package main

import (
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
)

const sendPacketABI = `[{
  "type":"event","name":"SendPacket","anonymous":false,
  "inputs":[
    {"name":"clientId","type":"string","indexed":true},
    {"name":"sequence","type":"uint256","indexed":true},
    {"name":"packet","type":"tuple","indexed":false,"components":[
      {"name":"sequence","type":"uint64"},
      {"name":"sourceClient","type":"string"},
      {"name":"destClient","type":"string"},
      {"name":"timeoutTimestamp","type":"uint64"},
      {"name":"payloads","type":"tuple[]","components":[
        {"name":"sourcePort","type":"string"},
        {"name":"destPort","type":"string"},
        {"name":"version","type":"string"},
        {"name":"encoding","type":"string"},
        {"name":"value","type":"bytes"}
      ]}
    ]}
  ]}]`

type solPayload struct {
	SourcePort string
	DestPort   string
	Version    string
	Encoding   string
	Value      []byte
}

type solPacket struct {
	Sequence         uint64
	SourceClient     string
	DestClient       string
	TimeoutTimestamp uint64
	Payloads         []solPayload
}

func main() {
	rpcURL := flag.String("besu-rpc", "http://127.0.0.1:8745", "Besu JSON-RPC endpoint")
	txHash := flag.String("tx", "", "transaction hash of the sendTransfer")
	onchain := flag.String("commitment", "", "commitment read from Besu storage, to cross-check")
	toSolidity := flag.String("to-solidity", "", "reverse direction: given a protobuf packet hex, print the Solidity tuple for cast. Used to submit a cbdc-node packet to the counterparty's ICS26Router")
	flag.Parse()

	if *toSolidity != "" {
		bz, err := hex.DecodeString(strings.TrimPrefix(*toSolidity, "0x"))
		must(err, "decode packet hex")
		var pk channeltypesv2.Packet
		must(pk.Unmarshal(bz), "unmarshal packet")
		// The Solidity Packet tuple, in the field order IICS26RouterMsgs.Packet
		// declares: (sequence, sourceClient, destClient, timeoutTimestamp, payloads[]).
		var pls []string
		for _, pl := range pk.Payloads {
			pls = append(pls, fmt.Sprintf(`("%s","%s","%s","%s",0x%s)`,
				pl.SourcePort, pl.DestinationPort, pl.Version, pl.Encoding, hex.EncodeToString(pl.Value)))
		}
		fmt.Printf("(%d,\"%s\",\"%s\",%d,[%s])\n",
			pk.Sequence, pk.SourceClient, pk.DestinationClient, pk.TimeoutTimestamp, strings.Join(pls, ","))
		return
	}

	if *txHash == "" {
		fmt.Fprintln(os.Stderr, "--tx is required")
		os.Exit(1)
	}

	ctx := context.Background()
	client, err := ethclient.DialContext(ctx, *rpcURL)
	must(err, "dial")
	defer client.Close()

	receipt, err := client.TransactionReceipt(ctx, common.HexToHash(*txHash))
	must(err, "receipt")

	parsed, err := abi.JSON(strings.NewReader(sendPacketABI))
	must(err, "parse abi")
	topic := parsed.Events["SendPacket"].ID

	var sol solPacket
	found := false
	for _, lg := range receipt.Logs {
		if len(lg.Topics) == 0 || lg.Topics[0] != topic {
			continue
		}
		out, err := parsed.Unpack("SendPacket", lg.Data)
		must(err, "unpack")
		// The single non-indexed argument is the packet tuple; go-ethereum
		// decodes it into an anonymous struct, so re-marshal through the ABI
		// argument set to land it in ours.
		err = parsed.Events["SendPacket"].Inputs.NonIndexed().Copy(&struct {
			Packet *solPacket
		}{Packet: &sol}, out)
		must(err, "copy")
		found = true
		break
	}
	if !found {
		fmt.Fprintln(os.Stderr, "no SendPacket event in that transaction")
		//nolint:gocritic // exiting main; the OS reclaims what the defer would have released
		os.Exit(1)
	}

	packet := channeltypesv2.Packet{
		Sequence:          sol.Sequence,
		SourceClient:      sol.SourceClient,
		DestinationClient: sol.DestClient,
		TimeoutTimestamp:  sol.TimeoutTimestamp,
	}
	for _, p := range sol.Payloads {
		packet.Payloads = append(packet.Payloads, channeltypesv2.Payload{
			SourcePort:      p.SourcePort,
			DestinationPort: p.DestPort,
			Version:         p.Version,
			Encoding:        p.Encoding,
			Value:           p.Value,
		})
	}

	bz, err := packet.Marshal()
	must(err, "marshal packet")

	goCommitment := channeltypesv2.CommitPacket(packet)

	fmt.Printf("sequence          %d\n", packet.Sequence)
	fmt.Printf("source -> dest    %s -> %s\n", packet.SourceClient, packet.DestinationClient)
	fmt.Printf("timeout           %d\n", packet.TimeoutTimestamp)
	for i, p := range packet.Payloads {
		fmt.Printf("payload[%d]        %s/%s  version=%s encoding=%s value=%d bytes\n",
			i, p.SourcePort, p.DestinationPort, p.Version, p.Encoding, len(p.Value))
	}
	fmt.Printf("\ngo commitment     0x%s\n", hex.EncodeToString(goCommitment))
	if *onchain != "" {
		want := strings.TrimPrefix(strings.ToLower(*onchain), "0x")
		if want == hex.EncodeToString(goCommitment) {
			fmt.Printf("besu commitment   0x%s  ✅ MATCH — Solidity and Go agree\n", want)
		} else {
			fmt.Printf("besu commitment   0x%s  ❌ MISMATCH\n", want)
			os.Exit(2)
		}
	}
	fmt.Printf("\npacket-hex        %s\n", hex.EncodeToString(bz))
}

func must(err error, what string) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", what, err)
		os.Exit(1)
	}
}
