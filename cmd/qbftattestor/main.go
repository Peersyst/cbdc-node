// Command qbftattestor is the attestor sidecar for the outbound corridor leg.
//
// WHAT IT IS FOR
//
// The spoke's AttestationLightClient does not verify cbdc-node's consensus. It
// verifies m-of-n signatures asserting that a height had a timestamp, or that a
// packet commitment existed. Something has to produce those signatures, and that
// something is this process.
//
// THE ONE RULE THAT MATTERS
//
// An attestor NEVER signs what it is told. It signs what it has independently
// verified against its own view of cbdc-node. The relayer asks "please attest
// height H"; this process queries cbdc-node itself, and signs only its own
// answer. If it signed the caller's claims, the relayer could mint vouchers out
// of nothing and the entire trust model would be theatre -- the signature would
// attest to the relayer's honesty rather than the chain's state.
//
// That is why this is a separate process from the relayer, holds the only key,
// and exposes no endpoint that accepts a timestamp or a commitment as input.
//
// FREEZE SAFETY
//
// Signing two different timestamps for one height freezes the client
// permanently, with no unfreeze. This process remembers every height it has
// attested and refuses to sign a second, different timestamp for it.
//
// 🔴 THE GUARD IS NOT SUFFICIENT, AND THIS COMMENT PREVIOUSLY CLAIMED OTHERWISE.
// `seen` is in memory only. It starts EMPTY on every restart -- there is no
// re-derivation from the chain, despite an earlier version of this comment
// saying so. The map therefore protects nothing in the one scenario that
// matters: cbdc-node is re-genesised (local-node.sh does `rm -rf $HOMEDIR`, so
// this is the routine workflow), heights repeat with new timestamps, and a
// restarted sidecar signs the new one against a light client that still holds
// the old. That freezes the client permanently and strands the escrow.
//
// What actually protects the rig today is CometBFT's per-height determinism,
// not this map -- and determinism is exactly what a re-genesis breaks. The real
// fix is to bind attestations to a chain identity (chain-id or genesis hash) so
// a re-genesis cannot collide, rather than to persist the map.
package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/peersyst/cbdc-node/x/qbftclient/attestor"
)

type server struct {
	key    *ecdsa.PrivateKey
	chain  *cbdcClient
	client string // the cbdc-node client id packets are sent from

	mu   sync.Mutex
	seen map[uint64]uint64 // height -> timestamp already attested
	// lowWater is the oldest height still in `seen`. Everything below it has
	// been evicted and is no longer guarded.
	lowWater uint64
}

// seenLimit bounds `seen`, which would otherwise grow by one entry per attested
// height forever.
//
// ⚠️ Eviction is not free: an evicted height is no longer guarded, so a second,
// conflicting attestation for it would be signed and would freeze the client.
// That is acceptable only because the guard is already known to be insufficient
// (it is in-memory and empty after a restart -- see the package doc), and
// because heights are attested in roughly increasing order, so evicted heights
// are ones the corridor has long moved past. The real fix is to bind
// attestations to a chain identity so a repeated height cannot collide at all,
// which makes this map unnecessary rather than merely bounded.
const seenLimit = 100_000

func main() {
	var (
		rpc      = flag.String("cbdc-rpc", "http://127.0.0.1:26657", "cbdc-node Tendermint RPC")
		listen   = flag.String("listen", "127.0.0.1:8ono", "address to serve on")
		clientID = flag.String("client-id", "qbftclient-0", "cbdc-node client id packets are sent from")
		keyHex   = flag.String("key", "", "attestor secp256k1 private key hex (or ATTESTOR_KEY env)")
		grpcAddr = flag.String("grpc", "127.0.0.1:8091", "AggregatorService gRPC address, as upstream cosmos-to-eth expects")
		// The signed payload carries no domain separation (see the attestor
		// package doc), so nothing in the signature binds it to one chain or
		// one light client -- the only binding is this process configuration.
		// All three are therefore required, not defaulted: a sidecar that does
		// not know its one legitimate target must not start.
		cbdcChainID = flag.String("cbdc-chain-id", "", "cosmos chain id this process attests (required, checked against the node)")
		lightCli    = flag.String("light-client", "", "AttestationLightClient address this key signs for (required)")
		besuChainID = flag.Uint64("besu-chain-id", 0, "EVM chain id the light client lives on (required)")
	)
	flag.Parse()

	if *listen == "127.0.0.1:8ono" {
		*listen = "127.0.0.1:8090"
	}
	k := *keyHex
	if k == "" {
		k = os.Getenv("ATTESTOR_KEY")
	}
	if k == "" {
		log.Fatal("attestor key required: -key or ATTESTOR_KEY")
	}
	if *cbdcChainID == "" || *lightCli == "" || *besuChainID == 0 {
		log.Fatal("required: -cbdc-chain-id -light-client -besu-chain-id (signatures carry no domain separation; this binding is all there is)")
	}
	key, err := crypto.HexToECDSA(trim0x(k))
	if err != nil {
		log.Fatalf("bad key: %v", err)
	}

	s := &server{
		key:    key,
		chain:  &cbdcClient{rpc: *rpc},
		client: *clientID,
		seen:   map[uint64]uint64{},
	}

	// A signature from this key verifies against any client trusting it, so a
	// sidecar pointed at the wrong node signs freely and nothing downstream
	// notices. Check the one thing that CAN be checked before signing anything:
	// that the node really is the configured chain. This is what catches a
	// re-genesis under a new id or a -cbdc-rpc pointed at the wrong network.
	network, err := s.chain.network(context.Background())
	if err != nil {
		log.Fatalf("cannot verify chain id against %s: %v", *rpc, err)
	}
	if network != *cbdcChainID {
		log.Fatalf("refusing to start: configured -cbdc-chain-id %q but node at %s reports %q", *cbdcChainID, *rpc, network)
	}

	log.Printf("attestor %s", crypto.PubkeyToAddress(key.PublicKey))
	log.Printf("verifying against %s, signing for client %s", *rpc, *clientID)
	log.Printf("bound to chain %s (confirmed by node), attesting for light client %s on EVM chain %d", *cbdcChainID, *lightCli, *besuChainID)
	log.Printf("listening on %s", *listen)

	if *grpcAddr != "" {
		go func() {
			if err := serveGRPC(*grpcAddr, s); err != nil {
				log.Fatalf("grpc: %v", err)
			}
		}()
	}

	http.HandleFunc("/attest/state", s.attestState)
	http.HandleFunc("/attest/packet", s.attestPacket)
	http.HandleFunc("/address", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"address": crypto.PubkeyToAddress(key.PublicKey).Hex()})
	})
	log.Fatal(http.ListenAndServe(*listen, nil))
}

// attestState signs (height, timestamp) where the timestamp is READ FROM THE
// CHAIN, never taken from the request. The caller supplies only a height.
func (s *server) attestState(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Height uint64 `json:"height"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Height == 0 {
		http.Error(w, "height required", http.StatusBadRequest)
		return
	}

	ts, err := s.chain.blockTimeSeconds(r.Context(), req.Height)
	if err != nil {
		http.Error(w, fmt.Sprintf("cannot verify height %d: %v", req.Height, err), http.StatusBadGateway)
		return
	}

	// Freeze guard. Two different timestamps for one height is the only way to
	// brick the client, and it is unrecoverable, so refuse rather than risk it.
	s.mu.Lock()
	if prev, ok := s.seen[req.Height]; ok && prev != ts {
		s.mu.Unlock()
		http.Error(w, fmt.Sprintf(
			"REFUSING: already attested height %d as %d, now reading %d -- signing both would freeze the client permanently",
			req.Height, prev, ts), http.StatusConflict)
		return
	}
	s.seen[req.Height] = ts
	s.evictLocked()
	s.mu.Unlock()

	proof, err := attestor.StateProof(s.key, req.Height, ts)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("attested state height=%d ts=%d", req.Height, ts)
	writeJSON(w, map[string]any{"height": req.Height, "timestamp": ts, "proof": "0x" + hex.EncodeToString(proof)})
}

// attestPacket signs a membership claim only after reading the commitment out of
// cbdc-node's own store at that height. The caller supplies the sequence; the
// commitment is ours.
func (s *server) attestPacket(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Height   uint64   `json:"height"`
		Sequence []uint64 `json:"sequences"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Height == 0 || len(req.Sequence) == 0 {
		http.Error(w, "height and sequences required", http.StatusBadRequest)
		return
	}

	packets := make([]attestor.PacketCompact, 0, len(req.Sequence))
	for _, seq := range req.Sequence {
		path := attestor.CommitmentPath(s.client, seq)
		commitment, err := s.chain.commitment(r.Context(), path, req.Height)
		if err != nil {
			http.Error(w, fmt.Sprintf("cannot verify packet %d at height %d: %v", seq, req.Height, err), http.StatusBadGateway)
			return
		}
		packets = append(packets, attestor.PacketCompact{
			Path:       attestor.PathHash(s.client, seq),
			Commitment: commitment,
		})
	}

	proof, err := attestor.PacketProof(s.key, req.Height, packets)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("attested %d packet(s) at height=%d", len(packets), req.Height)
	writeJSON(w, map[string]any{"height": req.Height, "proof": "0x" + hex.EncodeToString(proof)})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func trim0x(s string) string {
	if len(s) > 2 && (s[:2] == "0x" || s[:2] == "0X") {
		return s[2:]
	}
	return s
}

// evictLocked drops the oldest guarded heights once the map exceeds seenLimit.
// Caller must hold s.mu.
func (s *server) evictLocked() {
	if len(s.seen) <= seenLimit {
		return
	}
	for h := range s.seen {
		if s.lowWater == 0 || h < s.lowWater {
			s.lowWater = h
		}
	}
	for h := range s.seen {
		if len(s.seen) <= seenLimit {
			break
		}
		if h <= s.lowWater {
			delete(s.seen, h)
		}
	}
	log.Printf("seen map trimmed to %d entries; heights at or below %d are NO LONGER freeze-guarded", len(s.seen), s.lowWater)
}

// keccakPath hashes a full ICS-24 path for PacketCompact.Path.
func keccakPath(path []byte) [32]byte {
	return common.BytesToHash(crypto.Keccak256(path))
}
