// Command qbftattestor is the attestor sidecar for the outbound corridor leg.
//
// # WHAT IT IS FOR
//
// The spoke's AttestationLightClient does not verify cbdc-node's consensus. It
// verifies m-of-n signatures asserting that a height had a timestamp, or that a
// packet commitment existed. Something has to produce those signatures, and that
// something is this process.
//
// # THE ONE RULE THAT MATTERS
//
// An attestor NEVER signs what it is told. It signs what it has independently
// verified against its own view of cbdc-node. The relayer asks "please attest
// height H"; this process queries cbdc-node itself, and signs only its own
// answer. If it signed the caller's claims, the relayer could mint vouchers out
// of nothing and the entire trust model would be theater -- the signature would
// attest to the relayer's honesty rather than the chain's state.
//
// That is why this is a separate process from the relayer, holds the only key,
// and exposes no endpoint that accepts a timestamp or a commitment as input.
//
// # FREEZE SAFETY
//
// Signing two different timestamps for one height freezes the client
// permanently, with no unfreeze. Binding the signature itself to a chain
// identity is not possible -- the payload is {height, timestamp} and the
// deployed contract abi.decodes it into its own struct (see the attestor
// package doc) -- so the guard is process-side, in two layers:
//
//  1. Every (height, timestamp) this process attests is appended to a log
//     under -state-dir and fsync'd BEFORE the signature is produced, and
//     reloaded at startup. Durable before signing, never after: a crash
//     between signing and recording would leave a signature the guard has
//     forgotten. In memory only, the guard protected nothing across a
//     restart, which is exactly when it was needed.
//
//  2. The hash of block 1 is recorded at first run and compared on every
//     start. A re-genesis (local-node.sh does `rm -rf $HOMEDIR`, so it is the
//     routine dev workflow) restarts heights from 1 with new timestamps while
//     keeping the chain id, so the /status chain-id check below cannot see
//     it -- but block 1's hash changes. On mismatch this process refuses to
//     start, because a restarted sidecar with a wiped or empty log would
//     happily re-sign height N against a light client that still holds the
//     old timestamp. -reset-state is the explicit escape hatch for when the
//     light client has ALSO been redeployed.
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/peersyst/cbdc-node/x/qbftclient/attestor"
)

type server struct {
	// key is the Signer, not a raw private key: custody is the backend's
	// concern (see x/qbftclient/attestor/signer.go), not this process's.
	key    attestor.Signer
	chain  *cbdcClient
	client string // the cbdc-node client id packets are sent from

	mu   sync.Mutex
	seen map[uint64]uint64 // height -> timestamp already attested
	// seenLog is the durable backing for `seen`: append-only, fsync'd before
	// any signature is produced (see state.go).
	seenLog *os.File
	// seenCap bounds `seen` in memory (seenLimit in production; tests shrink it).
	seenCap int
	// lowWater is the highest height evicted from `seen`. At or below it,
	// absence from the map proves nothing, so guard refuses to sign.
	lowWater uint64
}

// seenLimit bounds the in-memory `seen` map, which would otherwise grow by one
// entry per attested height forever.
//
// Eviction no longer un-guards a height: guard REFUSES anything at or below
// the eviction low-water mark instead of signing it unchecked, because absence
// from the map proves nothing there and the append-only log has no index to
// consult. A refusal cannot freeze the client; an unchecked signature can.
// The durable log itself is never trimmed -- at ~30 bytes per attested height
// it costs a few MB per hundred thousand heights, cheap next to what it
// protects, and trimming it would silently narrow the restart guarantee.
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
		stateDir    = flag.String("state-dir", "", "directory for the durable freeze-guard state (required)")
		reset       = flag.Bool("reset-state", false, "DANGEROUS: discard the recorded chain identity and attested-height log; only valid when the light client has been redeployed")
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
	if *stateDir == "" {
		log.Fatal("required: -state-dir (the freeze guard must survive restarts; see the package doc)")
	}
	key, err := crypto.HexToECDSA(trim0x(k))
	if err != nil {
		log.Fatalf("bad key: %v", err)
	}

	// Local custody is still the default; -kms-key-id selects a remote backend
	// once one is implemented. The rest of the process cannot tell them apart.
	signer := attestor.NewLocalSigner(key)

	s := &server{
		key:     signer,
		chain:   &cbdcClient{rpc: *rpc},
		client:  *clientID,
		seen:    map[uint64]uint64{},
		seenCap: seenLimit,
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

	if err := os.MkdirAll(*stateDir, 0o700); err != nil {
		log.Fatalf("state dir: %v", err)
	}
	if *reset {
		log.Printf("!!! -reset-state: DISCARDING the recorded chain identity and attested-height log in %s", *stateDir)
		log.Printf("!!! this is safe ONLY if the AttestationLightClient has been redeployed; against the existing client, re-signing repeated heights WILL freeze it permanently")
		if err := resetState(*stateDir); err != nil {
			log.Fatalf("reset state: %v", err)
		}
	}
	// The chain-id check above cannot see a re-genesis that reuses the id;
	// block 1's hash can, so pin the state dir to the chain INSTANCE.
	b1, err := s.chain.blockHash(context.Background(), 1)
	if err != nil {
		log.Fatalf("cannot read block 1 hash from %s (needed for re-genesis detection): %v", *rpc, err)
	}
	if err := checkGenesis(*stateDir, *cbdcChainID, b1); err != nil {
		log.Fatalf("refusing to start: %v", err)
	}
	if err := s.openState(*stateDir); err != nil {
		log.Fatalf("state: %v", err)
	}

	log.Printf("attestor %s", signer.Address())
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
	http.HandleFunc("/attest/ack", s.attestAck)
	http.HandleFunc("/attest/absence", s.attestAbsence)
	http.HandleFunc("/address", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"address": signer.Address().Hex()})
	})
	// An explicit Server rather than ListenAndServe: the default has no timeouts
	// at all, so a client that opens a connection and never finishes its headers
	// holds a goroutine for as long as it likes. This process holds the attestor
	// key, so starving it is worth a stranger's while.
	srv := &http.Server{
		Addr:              *listen,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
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
	// The record is durable before anything is signed (see guard in state.go).
	if err := s.guard(req.Height, ts); err != nil {
		status := http.StatusConflict
		if errors.Is(err, errNotDurable) {
			status = http.StatusInternalServerError
		}
		http.Error(w, err.Error(), status)
		return
	}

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
//
// The near-duplicate of attestAck is deliberate. Folding them into one helper
// parameterised by path builder would save ~30 lines and introduce the one
// mistake this file cannot afford: CommitmentPath/PathHash and AckPath/
// AckPathHash must never be crossed, and a signature over the wrong path hash
// verifies against nothing. Two explicit handlers keep that pairing local and
// readable. dupl is right about the shape and wrong about the trade.
//
//nolint:dupl // parallel-by-design; see note above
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

// attestAck signs a membership claim for the ACKNOWLEDGEMENT path (kind 3):
// that cbdc-node wrote an ack for a packet it received. The spoke's router
// verifies it in ackPacket, which is what finally clears the send commitment
// (and with it the escrow hold) for a delivered packet. Same discipline as
// attestPacket: the caller supplies sequences, the ack commitment is read from
// our own node, and an ABSENT ack is an error, never a zero.
//
// The near-duplicate of attestAck is deliberate. Folding them into one helper
// parameterised by path builder would save ~30 lines and introduce the one
// mistake this file cannot afford: CommitmentPath/PathHash and AckPath/
// AckPathHash must never be crossed, and a signature over the wrong path hash
// verifies against nothing. Two explicit handlers keep that pairing local and
// readable. dupl is right about the shape and wrong about the trade.
//
//nolint:dupl // parallel-by-design; see note above
func (s *server) attestAck(w http.ResponseWriter, r *http.Request) {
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
		// The ack is keyed by the packet's DESTINATION client, which for a
		// packet received on cbdc-node is the same client id this process is
		// configured with -- both corridor directions share qbftclient-0 on
		// the cbdc-node side.
		path := attestor.AckPath(s.client, seq)
		commitment, err := s.chain.commitment(r.Context(), path, req.Height)
		if err != nil {
			http.Error(w, fmt.Sprintf("cannot verify ack %d at height %d: %v", seq, req.Height, err), http.StatusBadGateway)
			return
		}
		packets = append(packets, attestor.PacketCompact{
			Path:       attestor.AckPathHash(s.client, seq),
			Commitment: commitment,
		})
	}

	proof, err := attestor.PacketProof(s.key, req.Height, packets)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("attested %d ack(s) at height=%d", len(packets), req.Height)
	writeJSON(w, map[string]any{"height": req.Height, "proof": "0x" + hex.EncodeToString(proof)})
}

// attestAbsence signs a NON-membership claim: that no receipt exists for a
// sequence at a height. This is the most dangerous signature this process can
// produce. A membership attestation gone wrong mints at most a voucher the
// chain state backs; an absence attestation gone wrong -- signing "never
// received" about a packet that WAS received -- releases the counterparty's
// escrow while the recipient keeps the funds. So everything here is built to
// refuse: the sidecar queries the receipt path itself (kind 2, keyed by this
// side's client id -- NOT the kind 1 commitment path), and provenAbsent
// accepts nothing short of the node positively proving absence at exactly the
// requested height. "The node did not show a value" is never enough.
//
// Is absence at one height even safe to attest, when the packet could be
// received LATER? Yes, but only together with the timeout check the contract
// performs, and it is worth spelling out why the pieces interlock:
//
//   - verifyNonMembership returns the trusted timestamp at the proof height,
//     and the router requires it to be >= the packet's timeoutTimestamp
//     before refunding (ICS26Router.timeoutPacket).
//   - cbdc-node refuses to receive a packet whose timeout has passed
//     (ibc-go recvPacket: currentTimestamp >= timeoutTimestamp is rejected),
//     and block time is monotonic.
//
// So if the refund goes through, block time at the attested height had already
// passed the timeout, which means every later block is also past it and the
// receipt can never legally appear. Absence then really is permanent.
//
// What this process CANNOT enforce is the ts >= timeout comparison itself:
// the packet's timeout lives in the packet body on the spoke, outside this
// sidecar's one trust anchor, and an attacker-supplied copy of it would be
// worthless. The comparison therefore stays on-chain, evaluated against the
// same timestamp this process attests via /attest/state -- one trust base,
// checked where both inputs are authentic. Signing absence at a too-early
// height is thereby harmless: the router rejects the timeout, and nothing
// in the signature can be repurposed as a membership claim (a zero
// commitment never equals a real one in verifyMembership).
func (s *server) attestAbsence(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Height   uint64   `json:"height"`
		Sequence []uint64 `json:"sequences"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Height == 0 || len(req.Sequence) == 0 {
		http.Error(w, "height and sequences required", http.StatusBadRequest)
		return
	}

	// The block must exist on our node before its state is worth asking about,
	// and its time is what the router will compare against the packet timeout,
	// so return it: a caller can see BEFORE submitting whether the timeout has
	// actually passed at this height instead of burning gas to find out.
	ts, err := s.chain.blockTimeSeconds(r.Context(), req.Height)
	if err != nil {
		http.Error(w, fmt.Sprintf("cannot verify height %d: %v", req.Height, err), http.StatusBadGateway)
		return
	}

	packets := make([]attestor.PacketCompact, 0, len(req.Sequence))
	for _, seq := range req.Sequence {
		path := attestor.ReceiptPath(s.client, seq)
		if err := s.chain.provenAbsent(r.Context(), path, req.Height); err != nil {
			http.Error(w, fmt.Sprintf("REFUSING to attest absence of receipt %d at height %d: %v", seq, req.Height, err), http.StatusBadGateway)
			return
		}
		// Commitment stays the zero value: {receiptPathHash, bytes32(0)} is
		// exactly what verifyNonMembership demands for a timeout.
		packets = append(packets, attestor.PacketCompact{
			Path: attestor.ReceiptPathHash(s.client, seq),
		})
	}

	proof, err := attestor.PacketProof(s.key, req.Height, packets)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("attested ABSENCE of %d receipt(s) at height=%d ts=%d", len(packets), req.Height, ts)
	writeJSON(w, map[string]any{"height": req.Height, "timestamp": ts, "proof": "0x" + hex.EncodeToString(proof)})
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

// keccakPath hashes a full ICS-24 path for PacketCompact.Path.
func keccakPath(path []byte) [32]byte {
	return common.BytesToHash(crypto.Keccak256(path))
}
