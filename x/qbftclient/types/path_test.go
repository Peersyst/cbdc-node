package types_test

import (
	"encoding/binary"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// TestIBCStoreSlot recomputes the ERC-7201 namespace slot from its defining string
// instead of trusting the hex literal copied out of the contract.
//
// A wrong slot is the worst kind of wrong: proofs still verify, against storage that
// belongs to something else entirely.
//
//	solidity-ibc-eureka, contracts/utils/IBCStoreUpgradeable.sol:
//	  keccak256(abi.encode(uint256(keccak256("ibc.storage.IBCStore")) - 1)) & ~bytes32(uint256(0xff))
func TestIBCStoreSlot(t *testing.T) {
	inner := new(big.Int).SetBytes(crypto.Keccak256([]byte("ibc.storage.IBCStore")))
	inner.Sub(inner, big.NewInt(1))

	// abi.encode of a uint256 is its 32-byte big-endian form.
	got := crypto.Keccak256Hash(common.BigToHash(inner).Bytes())
	got[31] &= 0x00 // & ~bytes32(uint256(0xff))

	if got != types.IBCStoreSlot {
		t.Errorf("IBCStoreSlot = %s, recomputed %s", types.IBCStoreSlot, got)
	}
}

// The path is abi.encodePacked(clientId, uint8(kind), be64(sequence)) — no length
// prefix on the string, which is what distinguishes encodePacked from encode.
func TestPacketCommitmentPath(t *testing.T) {
	const clientID = "qbft-0"
	const sequence = 42

	got := types.PacketCommitmentPath(clientID, sequence)

	want := append([]byte(clientID), 0x01)
	want = binary.BigEndian.AppendUint64(want, sequence)

	if string(got) != string(want) {
		t.Errorf("path = %x, want %x", got, want)
	}
	if len(got) != len(clientID)+9 {
		t.Errorf("path length = %d, want %d", len(got), len(clientID)+9)
	}
}

// The three path kinds must not collide, or a receipt could satisfy a proof asked
// for a commitment.
func TestPathKindsDiffer(t *testing.T) {
	const clientID = "qbft-0"
	const sequence = 7

	commitment := types.PacketCommitmentSlot(clientID, sequence)
	receipt := types.PacketReceiptSlot(clientID, sequence)
	ack := types.PacketAckSlot(clientID, sequence)

	if commitment == receipt || commitment == ack || receipt == ack {
		t.Errorf("path kinds collide: commitment %s receipt %s ack %s", commitment, receipt, ack)
	}
}

// Solidity places mapping entries at keccak256(key ++ baseSlot) for value-type keys.
func TestCommitmentSlot(t *testing.T) {
	path := types.PacketCommitmentPath("qbft-0", 1)

	buf := append(crypto.Keccak256(path), types.IBCStoreSlot.Bytes()...)
	want := crypto.Keccak256Hash(buf)

	if got := types.CommitmentSlot(path); got != want {
		t.Errorf("slot = %s, want %s", got, want)
	}
}

func TestSequenceChangesSlot(t *testing.T) {
	a := types.PacketCommitmentSlot("qbft-0", 1)
	b := types.PacketCommitmentSlot("qbft-0", 2)
	if a == b {
		t.Error("different sequences must map to different slots")
	}
}

func TestClientIDChangesSlot(t *testing.T) {
	a := types.PacketCommitmentSlot("qbft-0", 1)
	b := types.PacketCommitmentSlot("qbft-1", 1)
	if a == b {
		t.Error("different clients must map to different slots")
	}
}
