package attestor

// ABI codec for the Solidity `IICS26RouterMsgs.Packet` struct, plus the rule
// that turns a packet into the ICS-24 path a given commitment kind lives at.
//
// WHY THE WIRE CARRIES PACKETS AND NOT PATHS
//
// aggregator.AggregatorService takes raw path bytes: the caller says which key
// to read, and the attestor reads it. That is safe for the VALUE -- the value
// is always read from our own node -- but it trusts the caller for the KEY, and
// the key encodes which client and which kind. A caller that asks for a receipt
// path while the server believes it is attesting a commitment gets a signature
// over the wrong claim.
//
// ibc_attestor.AttestationService closes that: the request carries the PACKET
// and a CommitmentType, and the attestor derives the path itself. The caller
// can no longer choose the key at all. Deriving it here rather than accepting
// it is the whole point, so PathForCommitmentType takes a packet, never a path.
//
// The encoding must match `Packet::abi_decode` in cosmos/ibc-attestor exactly:
// each packets[] element is its own abi.encode of one Packet tuple, NOT one
// encoding of a Packet[] array.

import (
	"fmt"

	"github.com/ethereum/go-ethereum/accounts/abi"
)

// SolPayload mirrors IICS26RouterMsgs.Payload field order. go-ethereum's packer
// matches struct fields to tuple components by name.
type SolPayload struct {
	SourcePort string
	DestPort   string
	Version    string
	Encoding   string
	Value      []byte
}

// SolPacket mirrors IICS26RouterMsgs.Packet field order.
type SolPacket struct {
	Sequence         uint64
	SourceClient     string
	DestClient       string
	TimeoutTimestamp uint64
	Payloads         []SolPayload
}

// CommitmentKind selects which ICS-24 store a packet's path refers to. The
// values match ibc_attestor.CommitmentType so the two never drift apart.
type CommitmentKind int32

const (
	// CommitmentKindPacket is the send commitment, written by the SOURCE.
	CommitmentKindPacket CommitmentKind = 0
	// CommitmentKindAck is the acknowledgement, written by the DESTINATION.
	CommitmentKindAck CommitmentKind = 1
	// CommitmentKindReceipt is the receipt, written by the DESTINATION, and the
	// only kind whose ABSENCE is what gets attested.
	CommitmentKindReceipt CommitmentKind = 2
)

var packetArgs = func() abi.Arguments {
	payload := []abi.ArgumentMarshaling{
		{Name: "sourcePort", Type: "string"},
		{Name: "destPort", Type: "string"},
		{Name: "version", Type: "string"},
		{Name: "encoding", Type: "string"},
		{Name: "value", Type: "bytes"},
	}
	packet, err := abi.NewType("tuple", "", []abi.ArgumentMarshaling{
		{Name: "sequence", Type: "uint64"},
		{Name: "sourceClient", Type: "string"},
		{Name: "destClient", Type: "string"},
		{Name: "timeoutTimestamp", Type: "uint64"},
		{Name: "payloads", Type: "tuple[]", Components: payload},
	})
	if err != nil {
		panic(fmt.Sprintf("attestor: building Packet abi type: %v", err))
	}
	return abi.Arguments{{Type: packet}}
}()

// EncodePacket returns abi.encode(Packet) for one packet, the form each element
// of PacketAttestationRequest.packets takes.
func EncodePacket(p SolPacket) ([]byte, error) {
	return packetArgs.Pack(p)
}

// DecodePacket is the inverse, for the server side of the same interface.
func DecodePacket(bz []byte) (SolPacket, error) {
	values, err := packetArgs.Unpack(bz)
	if err != nil {
		return SolPacket{}, fmt.Errorf("attestor: decoding Packet: %w", err)
	}
	var out SolPacket
	// go-ethereum decodes a tuple into an anonymous struct, so round-trip
	// through the argument set's Copy to land in the named type.
	if err := packetArgs.Copy(&struct{ Packet *SolPacket }{Packet: &out}, values); err != nil {
		return SolPacket{}, fmt.Errorf("attestor: copying Packet: %w", err)
	}
	return out, nil
}

// PathForCommitmentType returns the full ICS-24 path this packet's commitment
// of the given kind lives at.
//
// 🔴 The client id differs by kind and getting it wrong is silent: the send
// commitment is keyed by the packet's SOURCE client (the sender wrote it),
// while the ack and the receipt are keyed by its DESTINATION client (the
// receiver wrote them). Attesting a commitment under the destination's id
// reads an empty slot and looks like a missing packet; attesting a receipt
// under the source's id reads an empty slot and would attest ABSENCE of
// something that was never keyed there -- releasing escrow for a packet that
// may well have been delivered.
func PathForCommitmentType(p SolPacket, kind CommitmentKind) ([]byte, error) {
	switch kind {
	case CommitmentKindPacket:
		return CommitmentPath(p.SourceClient, p.Sequence), nil
	case CommitmentKindAck:
		return AckPath(p.DestClient, p.Sequence), nil
	case CommitmentKindReceipt:
		return ReceiptPath(p.DestClient, p.Sequence), nil
	default:
		return nil, fmt.Errorf("attestor: unknown commitment type %d", kind)
	}
}
