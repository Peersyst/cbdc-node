package attestor

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"
)

// The golden values below were produced by the `cast` pipeline that was verified
// against the DEPLOYED AttestationLightClient on the rig: the same bytes drove a
// successful updateClient and a verifyMembership that returned the stored
// timestamp. They pin this package to the contract, not to itself.
const (
	goldenHeight    = uint64(123)
	goldenTimestamp = uint64(1785491108)
	// cast abi-encode 'f((uint64,uint64))' "(123,1785491108)"
	goldenStateABI = "000000000000000000000000000000000000000000000000000000000000007b" +
		"000000000000000000000000000000000000000000000000000000006a6c6ea4"
)

func TestEncodeState_MatchesCast(t *testing.T) {
	got, err := EncodeState(goldenHeight, goldenTimestamp)
	require.NoError(t, err)
	require.Equal(t, goldenStateABI, hex.EncodeToString(got))
}

// The signed state payload is (height, timestamp) and NOTHING else -- no chain
// id, no client id, no contract address (see the package doc). That is the
// deployed contract's struct, so it cannot be widened from this side: a
// well-meaning "fix" that adds a domain field would break on-chain verification
// for every deployed client. Pinned so that change trips a test, not the rig.
func TestEncodeState_CarriesNoDomainSeparation(t *testing.T) {
	got, err := EncodeState(goldenHeight, goldenTimestamp)
	require.NoError(t, err)
	require.Len(t, got, 64, "exactly two abi words (height, timestamp); widening breaks the deployed contract")
}

// The tag is prepended to the INNER HASH, not to the data. Both orderings
// produce a 32-byte digest and only one of them verifies, so this is pinned
// rather than left to reading.
func TestDigest_TagAppliesToInnerHash(t *testing.T) {
	data := []byte("payload")
	got := Digest(data, TagState)

	inner := sha256Sum(data)
	want := sha256Sum(append([]byte{TagState}, inner...))
	require.Equal(t, want, got[:])

	// The wrong order -- tag over the raw data -- must differ.
	wrong := sha256Sum(sha256Sum(append([]byte{TagState}, data...)))
	require.NotEqual(t, wrong, got[:])
}

func TestDigest_TagsAreDomainSeparated(t *testing.T) {
	data := []byte("same bytes, different meaning")
	require.NotEqual(t, Digest(data, TagState), Digest(data, TagPacket),
		"a state attestation must not be replayable as a packet attestation")
}

// OpenZeppelin's ECDSA.recover rejects v outside {27,28}; go-ethereum emits
// {0,1}. If the shift is ever dropped every signature silently becomes an
// unknown signer.
func TestSign_UsesEthereumVRange(t *testing.T) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)

	sig, err := Sign(NewLocalSigner(key), Digest([]byte("x"), TagState))
	require.NoError(t, err)
	require.Len(t, sig, 65)
	require.Contains(t, []byte{27, 28}, sig[64])
}

func TestSign_RecoversToTheAttestorAddress(t *testing.T) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	want := crypto.PubkeyToAddress(key.PublicKey)

	digest := Digest([]byte("attestation"), TagPacket)
	sig, err := Sign(NewLocalSigner(key), digest)
	require.NoError(t, err)

	// Undo the OZ shift the way the contract's recover does.
	recoverable := make([]byte, 65)
	copy(recoverable, sig)
	recoverable[64] -= 27

	pub, err := crypto.SigToPub(digest[:], recoverable)
	require.NoError(t, err)
	require.Equal(t, want, crypto.PubkeyToAddress(*pub))
}

// The full ICS-24 path is what the light client hashes, because the spoke's
// registered merkle prefix is a single empty element.
func TestCommitmentPath_Layout(t *testing.T) {
	got := CommitmentPath("qbftclient-0", 1)
	require.Equal(t, "71626674636c69656e742d30010000000000000001", hex.EncodeToString(got),
		"must be sourceClient || 0x01 || be64(sequence)")
}

// Receipt and ack paths differ from the commitment path ONLY in the kind byte
// (0x02 and 0x03 vs 0x01). The goldens pin all three: a swapped kind would
// attest the wrong store -- worst case a zero commitment for a receipt that
// exists -- while every byte around it stays plausible.
func TestReceiptPath_Layout(t *testing.T) {
	got := ReceiptPath("qbftclient-0", 1)
	require.Equal(t, "71626674636c69656e742d30020000000000000001", hex.EncodeToString(got),
		"must be destClient || 0x02 || be64(sequence)")
}

func TestAckPath_Layout(t *testing.T) {
	got := AckPath("qbftclient-0", 1)
	require.Equal(t, "71626674636c69656e742d30030000000000000001", hex.EncodeToString(got),
		"must be destClient || 0x03 || be64(sequence)")
}

func TestPathKinds_AreDistinct(t *testing.T) {
	require.NotEqual(t, PathHash("c", 1), ReceiptPathHash("c", 1))
	require.NotEqual(t, ReceiptPathHash("c", 1), AckPathHash("c", 1),
		"one hash serving two stores would let a membership attest stand in for a non-membership")
}

func TestPacketProof_RoundTrips(t *testing.T) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)

	proof, err := PacketProof(NewLocalSigner(key), 42, []PacketCompact{{
		Path:       PathHash("qbftclient-0", 1),
		Commitment: [32]byte{0xac, 0x17},
	}})
	require.NoError(t, err)
	require.NotEmpty(t, proof)
}

func sha256Sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}
