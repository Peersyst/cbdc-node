package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"

	"github.com/peersyst/cbdc-node/x/qbftclient/attestor"
)

// abciResponse is the shape /abci_query returns; tests vary it to walk
// provenAbsent through every way a node can fail to prove absence.
type abciResponse struct {
	Code     int    `json:"code"`
	Log      string `json:"log"`
	Value    string `json:"value"`
	Height   string `json:"height"`
	ProofOps any    `json:"proofOps,omitempty"`
}

func fakeNode(t *testing.T, resp abciResponse, sawQuery *map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/abci_query"):
			if sawQuery != nil {
				m := map[string]string{}
				for k, v := range r.URL.Query() {
					m[k] = v[0]
				}
				*sawQuery = m
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"response": resp}})
		case strings.HasPrefix(r.URL.Path, "/block"):
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{
				"block": map[string]any{"header": map[string]any{"time": "2026-07-31T12:00:00Z", "height": "7"}},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

var provenEmpty = abciResponse{
	Code: 0, Value: "", Height: "7",
	ProofOps: map[string]any{"ops": []map[string]any{{"type": "ics23:iavl", "key": "", "data": ""}}},
}

// The one accepting case: the node succeeded, answered for exactly the height
// asked, produced proof ops, and showed no value. Everything else must refuse.
func TestProvenAbsent_AcceptsOnlyAProvenEmptyAnswer(t *testing.T) {
	var q map[string]string
	srv := fakeNode(t, provenEmpty, &q)
	c := &cbdcClient{rpc: srv.URL}

	require.NoError(t, c.provenAbsent(context.Background(), []byte("path"), 7))
	// prove=true is what turns "version missing" into a hard error
	// server-side; dropping it silently reopens the pruned-height ambiguity.
	// It must be the string "true": the RPC decodes prove as a JSON bool and
	// 500s on "1", which this fake (like any mock) cannot catch.
	require.Equal(t, "true", q["prove"])
	require.Equal(t, "7", q["height"])
}

func TestProvenAbsent_RefusesWhenValueExists(t *testing.T) {
	resp := provenEmpty
	resp.Value = "AQ==" // the receipt sentinel: the packet WAS received
	srv := fakeNode(t, resp, nil)
	c := &cbdcClient{rpc: srv.URL}

	err := c.provenAbsent(context.Background(), []byte("path"), 7)
	require.ErrorContains(t, err, "EXISTS")
}

func TestProvenAbsent_RefusesFailedQuery(t *testing.T) {
	srv := fakeNode(t, abciResponse{Code: 18, Log: "failed to load state at height 7", Height: "7"}, nil)
	c := &cbdcClient{rpc: srv.URL}

	err := c.provenAbsent(context.Background(), []byte("path"), 7)
	require.ErrorContains(t, err, "not absence")
}

func TestProvenAbsent_RefusesAnswerForDifferentHeight(t *testing.T) {
	resp := provenEmpty
	resp.Height = "6"
	srv := fakeNode(t, resp, nil)
	c := &cbdcClient{rpc: srv.URL}

	err := c.provenAbsent(context.Background(), []byte("path"), 7)
	require.ErrorContains(t, err, "did not evaluate")
}

// The trap this whole function exists for: the SDK's IAVL store answers a
// query for a pruned or nonexistent version with code 0 and an empty value --
// indistinguishable from genuine absence except for the missing proof ops.
func TestProvenAbsent_RefusesEmptyAnswerWithoutProof(t *testing.T) {
	resp := provenEmpty
	resp.ProofOps = nil
	srv := fakeNode(t, resp, nil)
	c := &cbdcClient{rpc: srv.URL}

	err := c.provenAbsent(context.Background(), []byte("path"), 7)
	require.ErrorContains(t, err, "pruned")
}

func TestProvenAbsent_RefusesFloatingHeightWithoutAsking(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("height < 2 must be refused before the node is even consulted")
	}))
	defer srv.Close()
	c := &cbdcClient{rpc: srv.URL}

	require.Error(t, c.provenAbsent(context.Background(), []byte("path"), 0))
	require.Error(t, c.provenAbsent(context.Background(), []byte("path"), 1))
}

func TestProvenAbsent_RefusesUnreachableNode(t *testing.T) {
	srv := fakeNode(t, provenEmpty, nil)
	srv.Close() // node down: "could not answer" proves nothing
	c := &cbdcClient{rpc: srv.URL}

	require.Error(t, c.provenAbsent(context.Background(), []byte("path"), 7))
}

// End to end through the handler: the signed payload must be EXACTLY the
// non-membership shape the contract checks -- {keccak256(receiptPath),
// bytes32(0)} at the requested height. crypto.Sign is deterministic (RFC
// 6979), so the whole proof can be compared byte for byte.
func TestAttestAbsence_SignsTheNonMembershipShape(t *testing.T) {
	srv := fakeNode(t, provenEmpty, nil)
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	s := &server{key: attestor.NewLocalSigner(key), chain: &cbdcClient{rpc: srv.URL}, client: "qbftclient-0"}

	req := httptest.NewRequest(http.MethodPost, "/attest/absence", strings.NewReader(`{"height":7,"sequences":[3]}`))
	rec := httptest.NewRecorder()
	s.attestAbsence(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var out struct {
		Proof string `json:"proof"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))

	want, err := attestor.PacketProof(attestor.NewLocalSigner(key), 7, []attestor.PacketCompact{{
		Path: attestor.ReceiptPathHash("qbftclient-0", 3),
		// Commitment stays zero: that IS the absence claim.
	}})
	require.NoError(t, err)
	require.Equal(t, "0x"+hex.EncodeToString(want), out.Proof)
}

func TestAttestAbsence_RefusesWhenReceiptExists(t *testing.T) {
	resp := provenEmpty
	resp.Value = "AQ=="
	srv := fakeNode(t, resp, nil)
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	s := &server{key: attestor.NewLocalSigner(key), chain: &cbdcClient{rpc: srv.URL}, client: "qbftclient-0"}

	req := httptest.NewRequest(http.MethodPost, "/attest/absence", strings.NewReader(`{"height":7,"sequences":[3]}`))
	rec := httptest.NewRecorder()
	s.attestAbsence(rec, req)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Contains(t, rec.Body.String(), "REFUSING")
}

// attestAck reads the ack commitment from the node's own store; an absent ack
// must be an error, never a zero -- a zero here would BE an absence claim.
func TestAttestAck_RefusesAbsentAck(t *testing.T) {
	srv := fakeNode(t, abciResponse{Code: 0, Value: "", Height: "7"}, nil)
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	s := &server{key: attestor.NewLocalSigner(key), chain: &cbdcClient{rpc: srv.URL}, client: "qbftclient-0"}

	req := httptest.NewRequest(http.MethodPost, "/attest/ack", strings.NewReader(`{"height":7,"sequences":[3]}`))
	rec := httptest.NewRecorder()
	s.attestAck(rec, req)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Contains(t, rec.Body.String(), "refusing")
}

func TestAttestAck_SignsTheStoredCommitment(t *testing.T) {
	stored := [32]byte{0xac, 0x01}
	srv := fakeNode(t, abciResponse{
		Code: 0, Height: "7",
		Value: jsonB64(stored[:]),
	}, nil)
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	s := &server{key: attestor.NewLocalSigner(key), chain: &cbdcClient{rpc: srv.URL}, client: "qbftclient-0"}

	req := httptest.NewRequest(http.MethodPost, "/attest/ack", strings.NewReader(`{"height":7,"sequences":[3]}`))
	rec := httptest.NewRecorder()
	s.attestAck(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var out struct {
		Proof string `json:"proof"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	want, err := attestor.PacketProof(attestor.NewLocalSigner(key), 7, []attestor.PacketCompact{{
		Path:       attestor.AckPathHash("qbftclient-0", 3),
		Commitment: stored,
	}})
	require.NoError(t, err)
	require.Equal(t, "0x"+hex.EncodeToString(want), out.Proof)
}

// jsonB64 encodes bytes the way CometBFT's JSON does (std base64), via the
// same json machinery the client decodes with.
func jsonB64(b []byte) string {
	out, _ := json.Marshal(b)
	return strings.Trim(string(out), `"`)
}
