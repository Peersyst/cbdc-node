// Command keystore-import converts a raw hex attestor key into the Web3 Secret
// Storage (v3) keystore that cosmos/ibc-attestor's local signer reads.
//
// # WHY THIS EXISTS AS A TOOL AND NOT A ONE-LINER
//
// The attestor address is written into AttestationLightClient's constructor and
// the set has no setter, so the key CANNOT be regenerated without redeploying
// the light client and migrating the client id behind it. Upstream's `key`
// subcommand offers only `generate` and `show` -- there is no import -- so the
// only way to adopt upstream while keeping the existing address is to write the
// keystore directly. Doing that by hand during a cutover is how a key gets
// mistyped, so it lives here and verifies its own output.
//
// It refuses to write a keystore whose recovered address is not the one
// expected, which is the whole safety property: a keystore for the wrong key
// produces signatures the light client rejects as an unknown signer, and that
// failure looks identical to a dozen other things at 3am.
//
// Usage:
//
//	go run ./scripts/corridor/keystore-import \
//	  -in  "$CORRIDOR_SECRETS/attestor-key.scenb.json" \
//	  -out "$CORRIDOR_SECRETS/attestor-keystore.scenb" \
//	  -password-file "$CORRIDOR_SECRETS/attestor-keystore.scenb.pass"
//
// CORRIDOR_SECRETS (default ~/.config/cbdc-corridor) is set by
// scripts/corridor/corridor-env.sh. Key material is kept outside the worktree.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/crypto"
)

type keyFile struct {
	Address    string `json:"address"`
	PrivateKey string `json:"private_key"`
}

func main() {
	var (
		in     = flag.String("in", "", "JSON file with {address, private_key} (required)")
		out    = flag.String("out", "", "keystore file to write (required)")
		passIn = flag.String("password-file", "", "file holding the keystore password; generated if absent (required)")
	)
	flag.Parse()
	if *in == "" || *out == "" || *passIn == "" {
		flag.Usage()
		os.Exit(2)
	}

	raw, err := os.ReadFile(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	var kf keyFile
	if err := json.Unmarshal(raw, &kf); err != nil {
		log.Fatalf("parse %s: %v", *in, err)
	}
	priv, err := crypto.HexToECDSA(strings.TrimPrefix(kf.PrivateKey, "0x"))
	if err != nil {
		log.Fatalf("bad private key in %s: %v", *in, err)
	}

	// The expected address comes from the FILE, not from the key, so that a
	// mismatch between the two is caught here rather than on-chain.
	derived := crypto.PubkeyToAddress(priv.PublicKey)
	if kf.Address != "" && !strings.EqualFold(kf.Address, derived.Hex()) {
		log.Fatalf("refusing: %s records address %s but its private key derives %s", *in, kf.Address, derived.Hex())
	}

	password, err := loadOrCreatePassword(*passIn)
	if err != nil {
		log.Fatalf("password: %v", err)
	}

	// StandardScryptN/P rather than the Light parameters: this key can freeze a
	// light client permanently, and the keystore is written once.
	k := &keystore.Key{Address: derived, PrivateKey: priv}
	blob, err := keystore.EncryptKey(k, password, keystore.StandardScryptN, keystore.StandardScryptP)
	if err != nil {
		log.Fatalf("encrypt: %v", err)
	}

	// Verify by decrypting what was actually produced, before it is written
	// anywhere the attestor might read it. An unverified keystore is worse than
	// none: it fails at signing time, inside a corridor, not here.
	back, err := keystore.DecryptKey(blob, password)
	if err != nil {
		log.Fatalf("verify: cannot decrypt what was just encrypted: %v", err)
	}
	if back.Address != derived {
		log.Fatalf("verify: keystore recovers %s, expected %s", back.Address.Hex(), derived.Hex())
	}

	if err := os.WriteFile(*out, blob, 0o600); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
	fmt.Printf("keystore  %s\n", *out)
	fmt.Printf("address   %s  (unchanged -- no light client redeploy needed)\n", derived.Hex())
	fmt.Printf("password  %s\n", *passIn)
}

// loadOrCreatePassword reads an existing password file or creates one with 32
// bytes of entropy. Reusing an existing file matters for re-runs: regenerating
// the password would silently orphan a keystore already in use.
func loadOrCreatePassword(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		p := strings.TrimSpace(string(b))
		if p == "" {
			return "", fmt.Errorf("%s exists but is empty", path)
		}
		return p, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	p := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(p+"\n"), 0o600); err != nil {
		return "", err
	}
	return p, nil
}
