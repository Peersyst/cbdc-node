package main

import (
	"errors"
	"strings"
	"testing"

	pb "github.com/peersyst/cbdc-node/x/qbftclient/attestor/aggregatorpb"
)

func att(data string, sig string) *pb.GetAttestationsResponse {
	return &pb.GetAttestationsResponse{
		StateAttestation: &pb.AggregatedAttestation{
			Height:       7,
			AttestedData: []byte(data),
			Signatures:   [][]byte{[]byte(sig)},
		},
	}
}

func pickState(r *pb.GetAttestationsResponse) *pb.AggregatedAttestation {
	return r.GetStateAttestation()
}

func TestMerge_CollectsSignaturesWhenAllAgree(t *testing.T) {
	a := &aggregator{minSigs: 3}
	got, err := a.merge([]result{
		{addr: "a", resp: att("same", "sig-a")},
		{addr: "b", resp: att("same", "sig-b")},
		{addr: "c", resp: att("same", "sig-c")},
		{addr: "d", resp: att("same", "sig-d")},
	}, pickState, "state")
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if len(got.Signatures) != 4 {
		t.Fatalf("want 4 signatures, got %d", len(got.Signatures))
	}
	if string(got.AttestedData) != "same" {
		t.Fatalf("attested data not preserved: %q", got.AttestedData)
	}
}

func TestMerge_ToleratesFailuresUpToThreshold(t *testing.T) {
	a := &aggregator{minSigs: 3}
	got, err := a.merge([]result{
		{addr: "a", resp: att("same", "sig-a")},
		{addr: "b", err: errors.New("connection refused")},
		{addr: "c", resp: att("same", "sig-c")},
		{addr: "d", resp: att("same", "sig-d")},
	}, pickState, "state")
	if err != nil {
		t.Fatalf("one backend down must not fail a 3-of-4: %v", err)
	}
	if len(got.Signatures) != 3 {
		t.Fatalf("want 3 signatures, got %d", len(got.Signatures))
	}
}

func TestMerge_RefusesBelowThreshold(t *testing.T) {
	a := &aggregator{minSigs: 3}
	_, err := a.merge([]result{
		{addr: "a", resp: att("same", "sig-a")},
		{addr: "b", err: errors.New("connection refused")},
		{addr: "c", err: errors.New("connection refused")},
		{addr: "d", resp: att("same", "sig-d")},
	}, pickState, "state")
	if err == nil {
		t.Fatal("2 signatures must not satisfy a 3-of-4")
	}
	// The refusals belong in the error: a threshold failure is unactionable
	// without knowing which backends were unreachable.
	if !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("error should name the failing backends, got: %v", err)
	}
}

func TestMerge_RefusesDivergentAttestedBytes(t *testing.T) {
	a := &aggregator{minSigs: 2}
	// Two attestors reading the same chain at the same height cannot disagree
	// about the bytes. Merging signatures over different blobs would produce a
	// proof whose signatures each verify against a different digest -- i.e.
	// none of them against the one the contract computes.
	_, err := a.merge([]result{
		{addr: "a", resp: att("height-7-ts-100", "sig-a")},
		{addr: "b", resp: att("height-7-ts-999", "sig-b")},
	}, pickState, "state")
	if err == nil {
		t.Fatal("divergent attested bytes must be refused, not merged")
	}
	if !strings.Contains(err.Error(), "MISMATCH") {
		t.Fatalf("divergence should be reported as a mismatch, got: %v", err)
	}
}

func TestMerge_DoesNotResolveDivergenceByMajority(t *testing.T) {
	a := &aggregator{minSigs: 2}
	// Three agree and one differs. It is tempting to drop the outlier and
	// proceed -- but an attestor reading a different chain is a freeze risk
	// that must surface, not a vote to be outnumbered.
	_, err := a.merge([]result{
		{addr: "a", resp: att("same", "sig-a")},
		{addr: "b", resp: att("same", "sig-b")},
		{addr: "c", resp: att("same", "sig-c")},
		{addr: "d", resp: att("different", "sig-d")},
	}, pickState, "state")
	if err == nil {
		t.Fatal("a majority must not silently outvote a divergent attestor")
	}
}

func multiSigAtt(data string, sigs ...string) *pb.GetAttestationsResponse {
	raw := make([][]byte, len(sigs))
	for i, s := range sigs {
		raw[i] = []byte(s)
	}
	return &pb.GetAttestationsResponse{
		StateAttestation: &pb.AggregatedAttestation{
			Height:       7,
			AttestedData: []byte(data),
			Signatures:   raw,
		},
	}
}

func TestParseAttestors_RejectsDuplicates(t *testing.T) {
	// A repeated address would let one key count several times toward m-of-n.
	// The operator who typed it believes they have four attestors; telling
	// them beats silently running a weaker quorum than they configured.
	_, err := parseAttestors("a:8081,b:8082,a:8081")
	if err == nil {
		t.Fatal("a repeated attestor address must be fatal, not deduped")
	}
}

func TestParseAttestors_WhitespaceDoesNotDisguiseADuplicate(t *testing.T) {
	// " a" and "a" dial the same backend; comparison must happen after trimming.
	_, err := parseAttestors("a:8081, a:8081")
	if err == nil {
		t.Fatal("whitespace variants of the same address are still a duplicate")
	}
}

func TestParseAttestors_RejectsEmptyEntries(t *testing.T) {
	// "a,b," splits into three entries; an empty one must not inflate the
	// attestor count the -min-sigs check runs against.
	_, err := parseAttestors("a:8081,b:8082,")
	if err == nil {
		t.Fatal("an empty entry must be rejected, not counted as an attestor")
	}
}

func TestParseAttestors_TrimsAndPreservesDistinctList(t *testing.T) {
	addrs, err := parseAttestors(" a:8081, b:8082 ,c:8083")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(addrs) != 3 || addrs[0] != "a:8081" || addrs[1] != "b:8082" || addrs[2] != "c:8083" {
		t.Fatalf("want [a:8081 b:8082 c:8083], got %v", addrs)
	}
}

func TestMerge_OneBackendCannotMeetTheThresholdAlone(t *testing.T) {
	a := &aggregator{minSigs: 3}
	// One backend hands back three signatures in a single response. Whatever
	// produced them, it is ONE backend: the threshold counts distinct
	// attestors, and a compliant qbftattestor returns exactly one signature.
	_, err := a.merge([]result{
		{addr: "a", resp: multiSigAtt("same", "sig-1", "sig-2", "sig-3")},
	}, pickState, "state")
	if err == nil {
		t.Fatal("three signatures from one backend must not satisfy a 3-of-N")
	}
}

func TestMerge_RefusesMultiSignatureBackendButKeepsQuorum(t *testing.T) {
	a := &aggregator{minSigs: 2}
	// The anomalous backend is refused like an unreachable one -- logged and
	// excluded -- while the healthy majority still meets the threshold.
	got, err := a.merge([]result{
		{addr: "a", resp: multiSigAtt("same", "sig-1", "sig-2")},
		{addr: "b", resp: att("same", "sig-b")},
		{addr: "c", resp: att("same", "sig-c")},
	}, pickState, "state")
	if err != nil {
		t.Fatalf("two healthy backends still meet a 2-of-3: %v", err)
	}
	if len(got.Signatures) != 2 {
		t.Fatalf("want 2 signatures with the anomalous backend excluded, got %d", len(got.Signatures))
	}
}
