// Command qbftaggregator fans one attestation request out to N independent
// qbftattestor sidecars and merges their signatures into one proof.
//
// # WHY IT IS A SEPARATE PROCESS
//
// DEC-31 puts the attestor set at 3-of-4 from v2, drawn from cbdc-node's
// validator set. Nothing in the corridor could produce a 3-of-4 proof: the wire
// format has always carried `repeated bytes signatures`, but qbftattestor signs
// with its own single local key and returns a one-element array. The service is
// called AggregatorService because upstream expects an aggregator in FRONT of
// the attestors; this is that aggregator.
//
// It implements the same AggregatorService interface it consumes, so
// qbftproofapi points its -attestor-grpc at this process instead of at a single
// sidecar and needs no change at all.
//
// # WHAT IT MUST NOT DO
//
// It holds no key and verifies no chain state. It is a fan-out and a merge.
// Every signature it returns was produced by an attestor that independently
// read cbdc-node -- putting verification here would recreate the exact hole the
// attestor's "never sign what you are told" rule exists to close.
//
// # THE INVARIANT THAT MAKES THE MERGE LEGAL
//
// AttestationLightClient recovers EVERY signature against ONE digest computed
// from ONE attestationData blob. Signatures over different blobs cannot be
// merged -- they would each be individually valid and collectively meaningless.
// So the attested bytes from all backends must be byte-identical, and a
// divergence is refused rather than resolved. Divergence means two attestors
// genuinely disagree about cbdc-node's state at that height, which is a
// condition to alert on, not to paper over by picking a majority blob.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/peersyst/cbdc-node/x/qbftclient/attestor/aggregatorpb"
)

type backend struct {
	addr   string
	client pb.AggregatorServiceClient
}

type aggregator struct {
	backends []backend
	minSigs  int
	timeout  time.Duration
}

func main() {
	var (
		listen    = flag.String("listen", "127.0.0.1:8091", "address to serve AggregatorService on (what qbftproofapi dials)")
		attestors = flag.String("attestors", "", "comma-separated qbftattestor gRPC addresses (required)")
		minSigs   = flag.Int("min-sigs", 0, "signatures required to return a proof; must equal the light client's minRequiredSigs (required)")
		timeout   = flag.Duration("timeout", 10*time.Second, "per-attestor deadline")
	)
	flag.Parse()

	if *attestors == "" || *minSigs <= 0 {
		log.Fatal("required: -attestors -min-sigs")
	}
	addrs := strings.Split(*attestors, ",")
	if *minSigs > len(addrs) {
		log.Fatalf("-min-sigs %d exceeds the %d attestors configured: this can never produce a proof", *minSigs, len(addrs))
	}
	// Not an error, but it is the whole point of the exercise: a threshold that
	// any single attestor satisfies alone is 1-of-1 with extra hops.
	if *minSigs == 1 && len(addrs) > 1 {
		log.Printf("WARNING: -min-sigs 1 with %d attestors -- any one of them can produce a valid proof unaided", len(addrs))
	}

	a := &aggregator{minSigs: *minSigs, timeout: *timeout}
	for _, addr := range addrs {
		addr = strings.TrimSpace(addr)
		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			log.Fatalf("attestor %s: %v", addr, err)
		}
		a.backends = append(a.backends, backend{addr: addr, client: pb.NewAggregatorServiceClient(conn)})
	}

	lis, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen %s: %v", *listen, err)
	}
	srv := grpc.NewServer()
	pb.RegisterAggregatorServiceServer(srv, a)
	log.Printf("qbftaggregator on %s: %d-of-%d over %s", *listen, *minSigs, len(a.backends), *attestors)
	log.Fatal(srv.Serve(lis))
}

type result struct {
	addr string
	resp *pb.GetAttestationsResponse
	err  error
}

// GetAttestations asks every backend the SAME question and merges the answers.
//
// The request is forwarded verbatim: each attestor must attest the same height
// over the same packet paths in the same ORDER, because the packet attestation
// is an ABI-encoded array and its encoding is order-sensitive. Rebuilding the
// list per backend would produce signatures over different digests that look
// individually valid and merge into nothing.
func (a *aggregator) GetAttestations(ctx context.Context, req *pb.GetAttestationsRequest) (*pb.GetAttestationsResponse, error) {
	if req.GetHeight() == 0 {
		return nil, fmt.Errorf("height is required")
	}

	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	results := make([]result, len(a.backends))
	var wg sync.WaitGroup
	for i, b := range a.backends {
		wg.Add(1)
		go func(i int, b backend) {
			defer wg.Done()
			resp, err := b.client.GetAttestations(ctx, req)
			results[i] = result{addr: b.addr, resp: resp, err: err}
		}(i, b)
	}
	wg.Wait()

	state, err := a.merge(results, func(r *pb.GetAttestationsResponse) *pb.AggregatedAttestation {
		return r.GetStateAttestation()
	}, "state")
	if err != nil {
		return nil, err
	}

	out := &pb.GetAttestationsResponse{StateAttestation: state}

	// A packet attestation is absent when the caller asked for no packets, and
	// absent is not the same as unavailable: only merge when one was requested.
	if len(req.GetPackets()) > 0 {
		packet, err := a.merge(results, func(r *pb.GetAttestationsResponse) *pb.AggregatedAttestation {
			return r.GetPacketAttestation()
		}, "packet")
		if err != nil {
			return nil, err
		}
		out.PacketAttestation = packet
	}

	return out, nil
}

// merge collects one attestation kind across all backends, refusing on any
// disagreement about the attested bytes and requiring minSigs signatures.
func (a *aggregator) merge(
	results []result,
	pick func(*pb.GetAttestationsResponse) *pb.AggregatedAttestation,
	kind string,
) (*pb.AggregatedAttestation, error) {
	var merged *pb.AggregatedAttestation
	var sigs [][]byte
	var refused []string

	for _, r := range results {
		if r.err != nil {
			// One attestor being down is survivable up to the threshold, so it
			// is logged and counted, never fatal on its own.
			refused = append(refused, fmt.Sprintf("%s: %v", r.addr, r.err))
			continue
		}
		att := pick(r.resp)
		if att == nil || len(att.GetAttestedData()) == 0 {
			refused = append(refused, fmt.Sprintf("%s: no %s attestation returned", r.addr, kind))
			continue
		}
		if merged == nil {
			merged = &pb.AggregatedAttestation{
				Height:       att.GetHeight(),
				Timestamp:    att.Timestamp,
				AttestedData: att.GetAttestedData(),
			}
		} else if !bytes.Equal(merged.AttestedData, att.GetAttestedData()) {
			// Terminal, and deliberately not resolved by majority: two
			// attestors reading the same chain at the same height MUST produce
			// identical bytes. Different bytes mean one of them is reading a
			// different chain, or a re-genesised one -- and signing past that
			// is how a light client gets permanently frozen.
			return nil, fmt.Errorf(
				"%s attestation MISMATCH at height %d: %s returned different attested bytes than the first backend. "+
					"Two attestors disagree about cbdc-node's state; do not retry, investigate which one is wrong",
				kind, att.GetHeight(), r.addr)
		}
		sigs = append(sigs, att.GetSignatures()...)
	}

	if len(sigs) < a.minSigs {
		return nil, fmt.Errorf(
			"%s attestation has %d signature(s), need %d: %s",
			kind, len(sigs), a.minSigs, strings.Join(refused, "; "))
	}
	if len(refused) > 0 {
		log.Printf("%s height=%d: proceeding with %d/%d signatures; refusals: %s",
			kind, merged.GetHeight(), len(sigs), len(a.backends), strings.Join(refused, "; "))
	}
	merged.Signatures = sigs
	return merged, nil
}
