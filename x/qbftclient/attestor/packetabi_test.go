package attestor

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func samplePacket() SolPacket {
	return SolPacket{
		Sequence:         7,
		SourceClient:     "client-0",
		DestClient:       "qbftclient-0",
		TimeoutTimestamp: 1786700000,
		Payloads: []SolPayload{{
			SourcePort: "transfer", DestPort: "transfer",
			Version: "ics20-1", Encoding: "application/x-solidity-abi",
			Value: []byte{0xde, 0xad, 0xbe, 0xef},
		}},
	}
}

func TestEncodePacketRoundTrip(t *testing.T) {
	in := samplePacket()
	bz, err := EncodePacket(in)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	out, err := DecodePacket(bz)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Sequence != in.Sequence || out.SourceClient != in.SourceClient ||
		out.DestClient != in.DestClient || out.TimeoutTimestamp != in.TimeoutTimestamp {
		t.Fatalf("header mismatch: got %+v want %+v", out, in)
	}
	if len(out.Payloads) != 1 || !bytes.Equal(out.Payloads[0].Value, in.Payloads[0].Value) ||
		out.Payloads[0].Encoding != in.Payloads[0].Encoding {
		t.Fatalf("payload mismatch: got %+v", out.Payloads)
	}
}

// TestPathForCommitmentType_ClientKeying pins the rule that differs per kind and
// is silent when wrong: the send commitment is keyed by the SOURCE client, the
// ack and receipt by the DESTINATION. Attesting a receipt under the source's id
// would read an empty slot and attest ABSENCE of something never keyed there --
// releasing escrow for a packet that may have been delivered.
func TestPathForCommitmentType_ClientKeying(t *testing.T) {
	p := samplePacket()
	for _, tc := range []struct {
		kind CommitmentKind
		want string
	}{
		{CommitmentKindPacket, hex.EncodeToString(CommitmentPath("client-0", 7))},
		{CommitmentKindAck, hex.EncodeToString(AckPath("qbftclient-0", 7))},
		{CommitmentKindReceipt, hex.EncodeToString(ReceiptPath("qbftclient-0", 7))},
	} {
		got, err := PathForCommitmentType(p, tc.kind)
		if err != nil {
			t.Fatalf("kind %d: %v", tc.kind, err)
		}
		if hex.EncodeToString(got) != tc.want {
			t.Errorf("kind %d: got %x want %s", tc.kind, got, tc.want)
		}
	}
}

// The numeric values must equal ibc_attestor.CommitmentType's, because the two
// are converted into one another without a mapping table.
func TestCommitmentKindValuesMatchProto(t *testing.T) {
	if CommitmentKindPacket != 0 || CommitmentKindAck != 1 || CommitmentKindReceipt != 2 {
		t.Fatalf("CommitmentKind values drifted from the proto enum: %d %d %d",
			CommitmentKindPacket, CommitmentKindAck, CommitmentKindReceipt)
	}
}

func TestPathForCommitmentType_RejectsUnknown(t *testing.T) {
	if _, err := PathForCommitmentType(samplePacket(), CommitmentKind(9)); err == nil {
		t.Fatal("expected an error for an unknown commitment kind")
	}
}
