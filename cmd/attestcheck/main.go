// Command attestcheck reports which key an attestor is actually signing with,
// by asking it for a real attestation and recovering the signer from the
// signature.
//
// # WHY NOT JUST ASK IT
//
// cmd/qbftattestor served GET /address and up-corridor.sh compared that against
// the configured key. cosmos/ibc-attestor serves no such endpoint -- and the
// endpoint was always the weaker check anyway, because it reports what a
// process BELIEVES rather than what it can prove. Recovering the address from a
// signature over a payload we independently reconstruct proves possession.
//
// The check it enables is not academic. The attestor set is fixed in
// AttestationLightClient's constructor with no setter, so an attestor signing
// with the wrong key produces proofs the client rejects as an unknown signer,
// and the only repair is redeploying the client and migrating the id behind it.
// The failure also looks like a dozen unrelated things at 3am. Catching it at
// bring-up costs one RPC.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/peersyst/cbdc-node/x/qbftclient/attestor"
	apb "github.com/peersyst/cbdc-node/x/qbftclient/attestor/attestorpb"
)

func main() {
	var (
		grpcAddr = flag.String("grpc", "127.0.0.1:8091", "attestor AttestationService address")
		cbdcRPC  = flag.String("cbdc-rpc", "http://127.0.0.1:26657", "cbdc-node CometBFT RPC")
		expect   = flag.String("expect", "", "if set, exit non-zero unless the recovered address matches")
	)
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	conn, err := grpc.NewClient(*grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		//nolint:gocritic // exiting main; the OS reclaims what the defer would have released
		log.Fatalf("dial %s: %v", *grpcAddr, err)
	}
	defer conn.Close()
	cli := apb.NewAttestationServiceClient(conn)

	// A height a few blocks back: the tip may not be readable everywhere yet,
	// and attesting an unreadable height is a different failure than a wrong key.
	tip, err := latestHeight(ctx, *cbdcRPC)
	if err != nil {
		log.Fatalf("cbdc rpc: %v", err)
	}
	// Guard before subtracting: tip is unsigned, so tip-5 on a chain shorter
	// than 5 blocks wraps to ~1.8e19 and the height check below never fires.
	if tip < 7 {
		log.Fatalf("chain is only %d blocks tall; nothing safe to attest yet", tip)
	}
	height := tip - 5

	resp, err := cli.StateAttestation(ctx, &apb.StateAttestationRequest{Height: height})
	if err != nil {
		log.Fatalf("StateAttestation(%d): %v", height, err)
	}
	att := resp.GetAttestation()
	if att == nil || len(att.GetSignature()) != 65 {
		log.Fatalf("attestor returned no usable signature for height %d", height)
	}

	// Recover over the digest the CONTRACT checks, rebuilt here from the
	// attested data. Recovering over anything else would prove nothing about
	// what the light client will accept.
	digest := attestor.Digest(att.GetAttestedData(), attestor.TagState)
	sig := append([]byte(nil), att.GetSignature()...)
	// go-ethereum wants v in {0,1}; the contract's ECDSA.recover wants 27/28,
	// and that is how it comes off the wire.
	if sig[64] >= 27 {
		sig[64] -= 27
	}
	pub, err := crypto.SigToPub(digest[:], sig)
	if err != nil {
		log.Fatalf("cannot recover signer: %v", err)
	}
	addr := crypto.PubkeyToAddress(*pub)

	fmt.Printf("%s\n", addr.Hex())
	if *expect != "" && !strings.EqualFold(*expect, addr.Hex()) {
		fmt.Fprintf(os.Stderr,
			"MISMATCH: attestor at %s signs as %s, expected %s.\n"+
				"  The expected address is the one baked into AttestationLightClient's\n"+
				"  constructor. Signing with any other key produces proofs the client\n"+
				"  rejects as an unknown signer, and the set has no setter.\n",
			*grpcAddr, addr.Hex(), *expect)
		os.Exit(1)
	}
}

func latestHeight(ctx context.Context, rpc string) (uint64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rpc+"/status", nil)
	if err != nil {
		return 0, err
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var out struct {
		Result struct {
			SyncInfo struct {
				LatestBlockHeight string `json:"latest_block_height"`
			} `json:"sync_info"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, err
	}
	var h uint64
	if _, err := fmt.Sscanf(out.Result.SyncInfo.LatestBlockHeight, "%d", &h); err != nil {
		return 0, fmt.Errorf("unparseable height %q", out.Result.SyncInfo.LatestBlockHeight)
	}
	return h, nil
}
