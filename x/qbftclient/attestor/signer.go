package attestor

// Signer decouples "produce the 65-byte signature the contract expects" from
// "hold an ecdsa.PrivateKey in this process".
//
// The interface exists for KMS/HSM custody: a CBDC attestor key must not be a
// hex string in a flag, and the attestor is the ONLY component in the corridor
// that still requires one (cosmos/ibc-relayer already supports remote signing).
//
// Address() is part of the contract rather than derived by the caller because a
// remote signer has no public key to derive from -- the address comes from the
// backend's own metadata, and up-corridor.sh's identity probe compares against
// /address, which is served from exactly this method.

import (
	"crypto/ecdsa"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/crypto/secp256k1"
)

// Signer produces attestation signatures. Sign returns 65 bytes, r||s||v, with
// v already shifted to 27/28 -- the exact shape AttestationLightClient's
// ECDSA.recover accepts.
type Signer interface {
	Sign(digest [32]byte) ([]byte, error)
	Address() common.Address
}

// LocalSigner holds the key in process. This is what every deployment uses
// today and what the devnet will keep using; it is not deprecated, it is simply
// no longer the only option.
type LocalSigner struct{ key *ecdsa.PrivateKey }

func NewLocalSigner(key *ecdsa.PrivateKey) *LocalSigner { return &LocalSigner{key: key} }

func (s *LocalSigner) Address() common.Address { return crypto.PubkeyToAddress(s.key.PublicKey) }

func (s *LocalSigner) Sign(digest [32]byte) ([]byte, error) {
	sig, err := crypto.Sign(digest[:], s.key)
	if err != nil {
		return nil, fmt.Errorf("sign: %w", err)
	}
	if len(sig) != 65 {
		return nil, fmt.Errorf("expected 65-byte signature, got %d", len(sig))
	}
	// go-ethereum emits v as 0/1; OpenZeppelin's ECDSA.recover requires 27/28
	// and rejects anything else, so the shift is mandatory rather than cosmetic.
	sig[64] += 27
	return sig, nil
}

// halfN is secp256k1n/2. OpenZeppelin's ECDSA.recover REVERTS on s above it
// (ECDSAInvalidSignatureS), so a high-s signature is not merely non-canonical
// here -- it fails on chain.
var halfN = new(big.Int).Rsh(secp256k1.S256().Params().N, 1)

// NormalizeRemote turns a raw (r, s) pair from an external signer into the
// 65-byte form the contract accepts, given the digest and the address the
// backend claims to sign for.
//
// Remote signers are why this exists and why it is not trivial:
//
//   - Cloud KMS returns (r, s) with NO recovery id. v cannot be read off the
//     signature; it has to be found by trying both parities and keeping the one
//     that recovers the expected address.
//   - KMS may legitimately return HIGH-s. secp256k1 signatures are malleable,
//     so (r, s) and (r, n-s) are both valid -- but the contract accepts only
//     the low-s form. Canonicalising must happen BEFORE the recovery search,
//     because flipping s also flips the parity that recovers correctly.
//
// Both failures present as "unknown signer" on chain, indistinguishable from a
// wrong key, which is why this is a shared helper rather than each backend's
// problem.
func NormalizeRemote(digest [32]byte, r, s *big.Int, want common.Address) ([]byte, error) {
	if s.Cmp(halfN) > 0 {
		s = new(big.Int).Sub(secp256k1.S256().Params().N, s)
	}
	sig := make([]byte, 65)
	r.FillBytes(sig[0:32])
	s.FillBytes(sig[32:64])

	for v := byte(0); v <= 1; v++ {
		sig[64] = v
		pub, err := crypto.SigToPub(digest[:], sig)
		if err != nil {
			continue
		}
		if crypto.PubkeyToAddress(*pub) == want {
			sig[64] = v + 27
			return sig, nil
		}
	}
	return nil, fmt.Errorf("no recovery id recovers %s: the backend signed a different digest, or it is not the key it claims to be", want)
}
