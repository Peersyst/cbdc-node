package attestor

import (
	"bytes"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/crypto/secp256k1"
)

// A remote backend returns (r, s) and nothing else. These tests pin the two
// ways that silently produces an "unknown signer" revert on chain: a missing
// recovery id, and a high-s signature that OpenZeppelin rejects outright.

func TestNormalizeRemote_RecoversMissingV(t *testing.T) {
	key, _ := crypto.GenerateKey()
	local := NewLocalSigner(key)
	digest := Digest([]byte("payload"), TagState)

	want, err := local.Sign(digest)
	if err != nil {
		t.Fatal(err)
	}

	// Throw away v, exactly as a KMS backend would.
	r := new(big.Int).SetBytes(want[0:32])
	s := new(big.Int).SetBytes(want[32:64])

	got, err := NormalizeRemote(digest, r, s, local.Address())
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("recovered signature differs\n got %x\nwant %x", got, want)
	}
	if got[64] != 27 && got[64] != 28 {
		t.Fatalf("v must be 27/28 for ECDSA.recover, got %d", got[64])
	}
}

func TestNormalizeRemote_CanonicalisesHighS(t *testing.T) {
	key, _ := crypto.GenerateKey()
	local := NewLocalSigner(key)
	digest := Digest([]byte("payload"), TagPacket)

	want, err := local.Sign(digest)
	if err != nil {
		t.Fatal(err)
	}
	r := new(big.Int).SetBytes(want[0:32])
	s := new(big.Int).SetBytes(want[32:64])

	// (r, n-s) is an equally valid signature over the same digest and the same
	// key -- secp256k1 is malleable. A KMS may return it, and the contract
	// reverts on it. Feeding the malleated form in must yield the canonical one.
	high := new(big.Int).Sub(secp256k1.S256().Params().N, s)
	if high.Cmp(halfN) <= 0 {
		t.Skip("generated key produced a signature whose complement is also low-s")
	}

	got, err := NormalizeRemote(digest, r, high, local.Address())
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("high-s not canonicalised\n got %x\nwant %x", got, want)
	}
}

func TestNormalizeRemote_RejectsWrongSigner(t *testing.T) {
	key, _ := crypto.GenerateKey()
	other, _ := crypto.GenerateKey()
	local := NewLocalSigner(key)
	digest := Digest([]byte("payload"), TagState)

	sig, _ := local.Sign(digest)
	r := new(big.Int).SetBytes(sig[0:32])
	s := new(big.Int).SetBytes(sig[32:64])

	// A backend that signed with a different key must be caught here rather
	// than on chain, where it is indistinguishable from a misconfigured
	// attestor set.
	if _, err := NormalizeRemote(digest, r, s, crypto.PubkeyToAddress(other.PublicKey)); err == nil {
		t.Fatal("expected a signature not matching the claimed address to be rejected")
	}
}
