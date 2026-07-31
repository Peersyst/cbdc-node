// Package attestor builds and signs the attestations that
// solidity-ibc-eureka's AttestationLightClient verifies on the spoke.
//
// It exists because the outbound leg of the corridor is not light-client IBC.
// Under DEC-30 the spoke verifies cbdc-node by m-of-n signatures rather than by
// consensus, so something has to produce those signatures -- there is no proof
// to relay, only an assertion to sign.
//
// The encodings here are not inferred. They mirror the contract byte for byte:
//
//	digest = sha256( tag || sha256(abi.encode(attestation)) )
//
// with tag 0x01 for state attestations and 0x02 for packet attestations, signed
// as a RAW digest -- not EIP-191. The contract calls ECDSA.recover on the digest
// directly, so a personal-sign prefix recovers the wrong address and the client
// rejects it as an unknown signer.
//
// NOTE: the upstream IBC_ATTESTOR_DESIGN.md is stale on both points. It documents
// the digest as a plain sha256 of the data with no domain tag, and the packet path
// hash as sha256. The deployed contract uses the tag byte above and keccak256 for
// the path. The contract is authoritative; the design doc is not.
//
// SECURITY: THE SIGNED PAYLOAD CARRIES NO DOMAIN SEPARATION.
//
// StateAttestation is {height, timestamp} and PacketAttestation is {height,
// packets} -- no chain id, no client id, no verifying contract address. A
// signature is therefore valid against ANY AttestationLightClient whose
// attestor set contains the key: reuse the key on a second corridor, or against
// a redeployed client, and attestations cross-replay. Worse, because two chains
// disagree on the timestamp at a given height number, a cross-replayed state
// attestation is itself a permanent-freeze trigger.
//
// This is a property of the deployed contract, not of this code: the verifier
// abi.decodes the signed bytes into its OWN structs, so widening them here just
// breaks on-chain verification (see TestEncodeState_CarriesNoDomainSeparation).
// cmd/qbftattestor mitigates at the process level -- it binds one key to one
// configured target and refuses to start if the node's reported chain id does
// not match its configuration -- but that is a mitigation, not a fix. The real
// fix is an upstream struct change (or a different light client), and until
// then every (key, client) pair must be unique per corridor and per deployment.
package attestor

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"fmt"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// Domain separation tags, from AttestationLightClient.sol.
const (
	TagState  byte = 0x01
	TagPacket byte = 0x02
)

// PacketCompact is one attested (path, commitment) pair. Path is the keccak256
// of the FULL ICS-24 path, which for a one-element merkle prefix is exactly
// sourceClient || 0x01 || be64(sequence).
type PacketCompact struct {
	Path       [32]byte
	Commitment [32]byte
}

var (
	stateTupleTy, _ = abi.NewType("tuple", "", []abi.ArgumentMarshaling{
		{Name: "height", Type: "uint64"},
		{Name: "timestamp", Type: "uint64"},
	})
	packetTupleTy, _ = abi.NewType("tuple", "", []abi.ArgumentMarshaling{
		{Name: "height", Type: "uint64"},
		{Name: "packets", Type: "tuple[]", Components: []abi.ArgumentMarshaling{
			{Name: "path", Type: "bytes32"},
			{Name: "commitment", Type: "bytes32"},
		}},
	})
	proofTupleTy, _ = abi.NewType("tuple", "", []abi.ArgumentMarshaling{
		{Name: "attestationData", Type: "bytes"},
		{Name: "signatures", Type: "bytes[]"},
	})
)

// EncodeState returns abi.encode(StateAttestation{height, timestamp}).
func EncodeState(height, timestamp uint64) ([]byte, error) {
	args := abi.Arguments{{Type: stateTupleTy}}
	return args.Pack(struct {
		Height    uint64 `abi:"height"`
		Timestamp uint64 `abi:"timestamp"`
	}{height, timestamp})
}

// EncodePackets returns abi.encode(PacketAttestation{height, packets}).
func EncodePackets(height uint64, packets []PacketCompact) ([]byte, error) {
	args := abi.Arguments{{Type: packetTupleTy}}
	return args.Pack(struct {
		Height  uint64          `abi:"height"`
		Packets []PacketCompact `abi:"packets"`
	}{height, packets})
}

// Digest is the value an attestor signs: sha256(tag || sha256(data)).
//
// The inner hash is taken first and the tag prepended to the RESULT, not to the
// data. Getting that order backwards produces a digest that verifies against
// nothing and is indistinguishable from a wrong key.
func Digest(data []byte, tag byte) [32]byte {
	inner := sha256.Sum256(data)
	return sha256.Sum256(append([]byte{tag}, inner[:]...))
}

// Sign produces the 65-byte r||s||v signature the contract expects.
//
// go-ethereum emits v as 0/1; OpenZeppelin's ECDSA.recover requires 27/28 and
// rejects anything else, so the shift is mandatory rather than cosmetic.
func Sign(key *ecdsa.PrivateKey, digest [32]byte) ([]byte, error) {
	sig, err := crypto.Sign(digest[:], key)
	if err != nil {
		return nil, fmt.Errorf("sign: %w", err)
	}
	if len(sig) != 65 {
		return nil, fmt.Errorf("expected 65-byte signature, got %d", len(sig))
	}
	sig[64] += 27
	return sig, nil
}

// EncodeProof returns abi.encode(AttestationProof{data, signatures}), which is
// what both updateClient and the router's proofCommitment field carry.
func EncodeProof(data []byte, signatures [][]byte) ([]byte, error) {
	args := abi.Arguments{{Type: proofTupleTy}}
	return args.Pack(struct {
		AttestationData []byte   `abi:"attestationData"`
		Signatures      [][]byte `abi:"signatures"`
	}{data, signatures})
}

// StateProof builds a signed update-client message for (height, timestamp).
func StateProof(key *ecdsa.PrivateKey, height, timestamp uint64) ([]byte, error) {
	data, err := EncodeState(height, timestamp)
	if err != nil {
		return nil, fmt.Errorf("encode state: %w", err)
	}
	sig, err := Sign(key, Digest(data, TagState))
	if err != nil {
		return nil, err
	}
	return EncodeProof(data, [][]byte{sig})
}

// PacketProof builds a signed membership proof for the given packets at height.
func PacketProof(key *ecdsa.PrivateKey, height uint64, packets []PacketCompact) ([]byte, error) {
	data, err := EncodePackets(height, packets)
	if err != nil {
		return nil, fmt.Errorf("encode packets: %w", err)
	}
	sig, err := Sign(key, Digest(data, TagPacket))
	if err != nil {
		return nil, err
	}
	return EncodeProof(data, [][]byte{sig})
}

// ics24Path assembles clientID || kind || be64(sequence), the layout shared by
// all three packet stores (ICS24Host.sol uses the same abi.encodePacked shape).
func ics24Path(clientID string, kind byte, sequence uint64) []byte {
	p := append([]byte(clientID), kind)
	var be [8]byte
	for i := 0; i < 8; i++ {
		be[7-i] = byte(sequence >> (8 * i))
	}
	return append(p, be[:]...)
}

// CommitmentPath returns the full ICS-24 commitment path for a packet:
// sourceClient || 0x01 || be64(sequence). The spoke's registered merkle prefix
// is a single EMPTY element, so this is exactly what the light client hashes.
func CommitmentPath(sourceClient string, sequence uint64) []byte {
	return ics24Path(sourceClient, 0x01, sequence)
}

// PathHash is the value that goes in PacketCompact.Path.
func PathHash(sourceClient string, sequence uint64) [32]byte {
	return common.BytesToHash(crypto.Keccak256(CommitmentPath(sourceClient, sequence)))
}

// ReceiptPath returns the full ICS-24 receipt path for a packet:
// destClient || 0x02 || be64(sequence). Kind 2, NOT the kind 1 commitment
// path: the receipt is written by the packet's DESTINATION, keyed by the
// destination's client id, and its ABSENCE is what a timeout attests. Hashing
// the commitment path here would attest non-membership of a key the router
// never checks, so the timeout would simply not verify -- but the mirror
// mistake (kind 2 where kind 1 belongs) would attest a zero commitment for a
// packet that exists, which is why the kind byte is not a parameter.
func ReceiptPath(destClient string, sequence uint64) []byte {
	return ics24Path(destClient, 0x02, sequence)
}

// ReceiptPathHash is the value that goes in PacketCompact.Path for a
// non-membership attestation. The contract accepts a timeout only if this
// exact hash appears in the attested set with Commitment == bytes32(0)
// (AttestationLightClient.verifyNonMembership).
func ReceiptPathHash(destClient string, sequence uint64) [32]byte {
	return common.BytesToHash(crypto.Keccak256(ReceiptPath(destClient, sequence)))
}

// AckPath returns the full ICS-24 acknowledgement path for a packet:
// destClient || 0x03 || be64(sequence). Written by the packet's DESTINATION
// when it receives; proving it as an ordinary membership is what lets the
// source chain's router clear the packet commitment (ackPacket).
func AckPath(destClient string, sequence uint64) []byte {
	return ics24Path(destClient, 0x03, sequence)
}

// AckPathHash is the value that goes in PacketCompact.Path for an
// acknowledgement membership attestation.
func AckPathHash(destClient string, sequence uint64) [32]byte {
	return common.BytesToHash(crypto.Keccak256(AckPath(destClient, sequence)))
}
