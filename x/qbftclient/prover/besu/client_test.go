package besu_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/peersyst/cbdc-node/x/qbftclient/prover/besu"
	qbfttestutil "github.com/peersyst/cbdc-node/x/qbftclient/testutil"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// jsonRPCServer answers eth_getBlockByNumber with a fixed block.
func jsonRPCServer(t *testing.T, block json.RawMessage) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		if req.Method != "eth_getBlockByNumber" {
			t.Errorf("unexpected method %q", req.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(
			`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":` + string(block) + `}`,
		)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
}

// blockJSON renders a header the way eth_getBlockByNumber does, with the hash the
// caller specifies rather than the correct one, so tests can force a mismatch.
func blockJSON(t *testing.T, h *ethtypes.Header, hash common.Hash) json.RawMessage {
	t.Helper()

	bz, err := json.Marshal(h)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(bz, &fields); err != nil {
		t.Fatalf("unmarshal header fields: %v", err)
	}
	if fields["hash"], err = json.Marshal(hash); err != nil {
		t.Fatalf("marshal hash: %v", err)
	}

	out, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal block: %v", err)
	}
	return out
}

func dial(t *testing.T, url string) *besu.Client {
	t.Helper()
	c, err := rpc.DialContext(context.Background(), url)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(c.Close)
	return besu.New(c)
}

// The header a node serves as JSON has to be reassembled, and every hash the light
// client checks is taken over that reassembly. This is the test that our
// reassembly agrees with the chain's.
func TestHeaderByNumber_AcceptsAMatchingHash(t *testing.T) {
	keys := qbfttestutil.Keys(t, 4)
	header := qbfttestutil.SealedHeader(t, keys, qbfttestutil.HeaderOpts{Height: 101, Time: 1_101, Seals: 3})

	want, err := types.BlockHash(header)
	if err != nil {
		t.Fatalf("BlockHash: %v", err)
	}

	srv := jsonRPCServer(t, blockJSON(t, header, want))
	defer srv.Close()

	got, err := dial(t, srv.URL).HeaderByNumber(context.Background(), 101)
	if err != nil {
		t.Fatalf("HeaderByNumber: %v", err)
	}
	if got.Number.Uint64() != 101 {
		t.Errorf("height = %d, want 101", got.Number)
	}
	if string(got.Extra) != string(header.Extra) {
		t.Error("extraData did not survive the JSON round trip")
	}
}

// The failure this guards against is silent: a header that decodes cleanly but
// re-encodes to different bytes verifies against nothing, and the error would
// otherwise surface as an unexplainable signature failure on-chain.
func TestHeaderByNumber_RejectsAHashMismatch(t *testing.T) {
	keys := qbfttestutil.Keys(t, 4)
	header := qbfttestutil.SealedHeader(t, keys, qbfttestutil.HeaderOpts{Height: 101, Time: 1_101, Seals: 3})

	srv := jsonRPCServer(t, blockJSON(t, header, common.HexToHash("0xdeadbeef")))
	defer srv.Close()

	_, err := dial(t, srv.URL).HeaderByNumber(context.Background(), 101)
	if err == nil {
		t.Fatal("a header whose hash does not match must be refused")
	}
	if !strings.Contains(err.Error(), "does not match this chain") {
		t.Errorf("the error should name the cause, got %v", err)
	}
}

func TestHeaderByNumber_MissingBlock(t *testing.T) {
	srv := jsonRPCServer(t, json.RawMessage("null"))
	defer srv.Close()

	_, err := dial(t, srv.URL).HeaderByNumber(context.Background(), 999)
	if err == nil || !strings.Contains(err.Error(), "no block at height") {
		t.Errorf("a missing block must say so, got %v", err)
	}
}
