package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestStoreValueSet pins the fail-closed contract: only a code-0 response may
// answer "set" or "not set"; every failure shape must surface as an error,
// never as (false, nil) -- which outbound would read as "timed out, refunded"
// and permanently strand the escrow behind a live commitment.
func TestStoreValueSet(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantSet bool
		wantErr string // substring the error must contain; "" means no error
	}{
		{"value set", http.StatusOK, `{"result":{"response":{"code":0,"value":"aGVsbG8="}}}`, true, ""},
		{"legitimately not set", http.StatusOK, `{"result":{"response":{"code":0,"value":""}}}`, false, ""},
		{"abci error code", http.StatusOK, `{"result":{"response":{"code":6,"log":"unknown store: ibc","value":""}}}`, false, "code=6"},
		{"json-rpc error object", http.StatusInternalServerError, `{"jsonrpc":"2.0","id":-1,"error":{"code":-32603,"message":"Internal error"}}`, false, "HTTP 500"},
		{"plain 500", http.StatusInternalServerError, "internal server error", false, "HTTP 500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := &cbdcRPC{rpc: srv.URL}
			set, err := c.storeValueSet(context.Background(), commitmentPath("qbftclient-0", 1))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if set != tc.wantSet {
					t.Fatalf("set = %v, want %v", set, tc.wantSet)
				}
				return
			}
			if err == nil {
				t.Fatalf("failure read as an answer: set=%v, err=nil; want error containing %q", set, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}
