package main

// EVM-side encoding: decoding SendPacket events out of Besu receipts and
// packing the ICS26Router calldata cosmos/ibc-relayer submits verbatim.

import (
	"fmt"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"

	channeltypesv2 "github.com/cosmos/ibc-go/v10/modules/core/04-channel/v2/types"
)

// routerABIJSON is the slice of solidity-ibc-eureka's ICS26Router this shim
// needs, copied from /tmp/eureka abi output (contracts/ICS26Router.sol). The
// SendPacket event doubles as the decoder for inbound receipts.
const routerABIJSON = `[
  {"type":"event","name":"SendPacket","anonymous":false,"inputs":[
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
  ]},
  {"type":"function","name":"updateClient","inputs":[
    {"name":"clientId","type":"string"},
    {"name":"updateMsg","type":"bytes"}
  ]},
  {"type":"function","name":"recvPacket","inputs":[
    {"name":"msg_","type":"tuple","components":[
      {"name":"packet","type":"tuple","components":[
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
      ]},
      {"name":"proofCommitment","type":"bytes"},
      {"name":"proofHeight","type":"tuple","components":[
        {"name":"revisionNumber","type":"uint64"},
        {"name":"revisionHeight","type":"uint64"}
      ]}
    ]}
  ]},
  {"type":"function","name":"multicall","inputs":[
    {"name":"data","type":"bytes[]"}
  ]}
]`

var routerABI = func() abi.ABI {
	parsed, err := abi.JSON(strings.NewReader(routerABIJSON))
	if err != nil {
		panic(fmt.Sprintf("routerABIJSON does not parse: %v", err))
	}
	return parsed
}()

// solPayload / solPacket mirror IICS26RouterMsgs field order; go-ethereum's
// abi packer matches struct fields to tuple components by name.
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

type solHeight struct {
	RevisionNumber uint64
	RevisionHeight uint64
}

type solMsgRecvPacket struct {
	Packet          solPacket
	ProofCommitment []byte
	ProofHeight     solHeight
}

// toSolPacket converts the protobuf packet cbdc-node emitted into the tuple
// ICS26Router.recvPacket expects. Same mapping as cmd/packetconv -to-solidity.
func toSolPacket(pk channeltypesv2.Packet) solPacket {
	out := solPacket{
		Sequence:         pk.Sequence,
		SourceClient:     pk.SourceClient,
		DestClient:       pk.DestinationClient,
		TimeoutTimestamp: pk.TimeoutTimestamp,
	}
	for _, pl := range pk.Payloads {
		out.Payloads = append(out.Payloads, solPayload{
			SourcePort: pl.SourcePort,
			DestPort:   pl.DestinationPort,
			Version:    pl.Version,
			Encoding:   pl.Encoding,
			Value:      pl.Value,
		})
	}
	return out
}

// fromSendPacketLog decodes one SendPacket event payload into the protobuf
// packet MsgRecvPacket carries. Inverse of toSolPacket, same mapping as
// cmd/packetconv.
func fromSendPacketLog(data []byte) (channeltypesv2.Packet, error) {
	out, err := routerABI.Unpack("SendPacket", data)
	if err != nil {
		return channeltypesv2.Packet{}, fmt.Errorf("unpack SendPacket: %w", err)
	}
	var sol solPacket
	// The single non-indexed argument is the packet tuple; go-ethereum decodes
	// it into an anonymous struct, so re-marshal through the ABI argument set.
	err = routerABI.Events["SendPacket"].Inputs.NonIndexed().Copy(&struct {
		Packet *solPacket
	}{Packet: &sol}, out)
	if err != nil {
		return channeltypesv2.Packet{}, fmt.Errorf("copy SendPacket: %w", err)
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
	return packet, nil
}

// multicallRecv packs multicall([updateClient(dstClient, stateProof),
// recvPacket(...)...]) — the exact calldata shape the relayer's EVM path
// expects back from proof-api: element 0 advances the light client, the rest
// deliver packets proved at attestedHeight.
func multicallRecv(dstClient string, stateProof []byte, packets []channeltypesv2.Packet, packetProof []byte, attestedHeight uint64) ([]byte, error) {
	update, err := routerABI.Pack("updateClient", dstClient, stateProof)
	if err != nil {
		return nil, fmt.Errorf("pack updateClient: %w", err)
	}
	calls := [][]byte{update}
	for _, pk := range packets {
		recv, err := routerABI.Pack("recvPacket", solMsgRecvPacket{
			Packet:          toSolPacket(pk),
			ProofCommitment: packetProof,
			ProofHeight:     solHeight{RevisionNumber: 0, RevisionHeight: attestedHeight},
		})
		if err != nil {
			return nil, fmt.Errorf("pack recvPacket seq %d: %w", pk.Sequence, err)
		}
		calls = append(calls, recv)
	}
	return routerABI.Pack("multicall", calls)
}
