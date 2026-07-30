package types

import (
	"encoding/binary"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// IBCStoreSlot is the ERC-7201 namespace slot of solidity-ibc-eureka's commitment
// store, and the base slot of the `commitments` mapping — which is the first field
// of the namespaced struct, so it sits at the namespace slot itself.
//
//	solidity-ibc-eureka: contracts/utils/IBCStoreUpgradeable.sol
//	  bytes32 private constant IBCSTORE_STORAGE_SLOT =
//	    0x1260944489272988d9df285149b5aa1b0f48f2136d6f416159f840a3e0747600;
//	  // keccak256(abi.encode(uint256(keccak256("ibc.storage.IBCStore")) - 1)) & ~bytes32(uint256(0xff))
//
//	struct IBCStoreStorage {
//	    mapping(bytes32 hashedPath => bytes32 commitment) commitments;  // field 0
//	    mapping(string clientId => uint64 prevSeqSend) prevSequenceSends;
//	}
//
// TestIBCStoreSlot recomputes it from the namespace string rather than trusting the
// literal, because a wrong slot does not fail loudly — it proves the wrong storage.
var IBCStoreSlot = common.HexToHash("0x1260944489272988d9df285149b5aa1b0f48f2136d6f416159f840a3e0747600")

// ICS-24 path discriminators, as solidity-ibc-eureka packs them.
//
//	contracts/utils/ICS24Host.sol — abi.encodePacked(clientId, uint8(kind), be64(sequence))
//
// These are byte-identical to what ibc-go produces on this side:
//
//	modules/core/24-host/v2/packet_keys.go
//	  PacketCommitmentBasePrefix = 1, PacketReceiptBasePrefix = 2, PacketAcknowledgementBasePrefix = 3
//	  PacketCommitmentKey(channelID, sequence) = []byte(channelID) || byte(1) || be64(sequence)
//
// The two implementations agree, which is why VerifyMembership hashes the path it
// is handed rather than rebuilding one: there is nothing to diverge.
const (
	pathKindCommitment = 1
	pathKindReceipt    = 2
	pathKindAck        = 3
)

// PacketCommitmentPath returns the ICS-24 path of a packet commitment in the packed
// form the EVM side uses: the client id's raw bytes, a one-byte discriminator, then
// the sequence big-endian. There is no length prefix — abi.encodePacked concatenates.
func PacketCommitmentPath(clientID string, sequence uint64) []byte {
	return packedPath(clientID, pathKindCommitment, sequence)
}

// PacketReceiptPath returns the ICS-24 path of a packet receipt.
func PacketReceiptPath(clientID string, sequence uint64) []byte {
	return packedPath(clientID, pathKindReceipt, sequence)
}

// PacketAckPath returns the ICS-24 path of a packet acknowledgement commitment.
func PacketAckPath(clientID string, sequence uint64) []byte {
	return packedPath(clientID, pathKindAck, sequence)
}

func packedPath(clientID string, kind byte, sequence uint64) []byte {
	out := make([]byte, 0, len(clientID)+1+8)
	out = append(out, clientID...)
	out = append(out, kind)
	return binary.BigEndian.AppendUint64(out, sequence)
}

// CommitmentSlot returns the storage slot holding the commitment for path.
//
// Two steps, both fixed by the contract: the mapping key is keccak256(path)
// (ICS24Host.packetCommitmentKeyCalldata), and Solidity places mapping entries at
// keccak256(key ++ baseSlot) for a value-type key.
func CommitmentSlot(path []byte) common.Hash {
	key := crypto.Keccak256(path)

	buf := make([]byte, 0, 64)
	buf = append(buf, key...)
	buf = append(buf, IBCStoreSlot.Bytes()...)
	return crypto.Keccak256Hash(buf)
}

// PacketCommitmentSlot is the slot a packet commitment for (clientID, sequence)
// occupies in the counterparty's storage trie.
func PacketCommitmentSlot(clientID string, sequence uint64) common.Hash {
	return CommitmentSlot(PacketCommitmentPath(clientID, sequence))
}

// PacketReceiptSlot is the slot a packet receipt occupies.
func PacketReceiptSlot(clientID string, sequence uint64) common.Hash {
	return CommitmentSlot(PacketReceiptPath(clientID, sequence))
}

// PacketAckSlot is the slot a packet acknowledgement commitment occupies.
func PacketAckSlot(clientID string, sequence uint64) common.Hash {
	return CommitmentSlot(PacketAckPath(clientID, sequence))
}
