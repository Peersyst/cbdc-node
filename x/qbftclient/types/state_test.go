package types_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

func validClientState() *types.ClientState {
	return &types.ClientState{
		ChainId:            1338,
		TrustingPeriod:     uint64((14 * 24 * time.Hour) / time.Second),
		MaxClockDrift:      10,
		LatestHeight:       100,
		IbcContractAddress: common.HexToAddress("0x00000000000000000000000000000000cafebabe").Bytes(),
	}
}

func TestClientStateValidate(t *testing.T) {
	if err := validClientState().Validate(); err != nil {
		t.Fatalf("valid client state rejected: %v", err)
	}

	for name, mutate := range map[string]func(*types.ClientState){
		"zero chain id":        func(cs *types.ClientState) { cs.ChainId = 0 },
		"zero trusting period": func(cs *types.ClientState) { cs.TrustingPeriod = 0 },
		"short address":        func(cs *types.ClientState) { cs.IbcContractAddress = []byte{0x01} },
		"frozen above latest":  func(cs *types.ClientState) { cs.FrozenHeight = cs.LatestHeight + 1 },
		"trusting period overflows a duration": func(cs *types.ClientState) {
			cs.TrustingPeriod = math.MaxUint64
		},
		"clock drift overflows a duration": func(cs *types.ClientState) {
			cs.MaxClockDrift = math.MaxUint64
		},
	} {
		t.Run(name, func(t *testing.T) {
			cs := validClientState()
			mutate(cs)
			if err := cs.Validate(); !errors.Is(err, types.ErrInvalidClientState) {
				t.Errorf("want ErrInvalidClientState, got %v", err)
			}
		})
	}
}

func TestClientStateFrozen(t *testing.T) {
	cs := validClientState()
	if cs.IsFrozen() {
		t.Error("a fresh client must not report frozen")
	}
	cs.FrozenHeight = 50
	if !cs.IsFrozen() {
		t.Error("a client with a frozen height must report frozen")
	}
}

func TestClientStateDurations(t *testing.T) {
	cs := validClientState()
	if got := cs.TrustingPeriodDuration(); got != 14*24*time.Hour {
		t.Errorf("trusting period = %s, want 336h", got)
	}
	if got := cs.MaxClockDriftDuration(); got != 10*time.Second {
		t.Errorf("clock drift = %s, want 10s", got)
	}
}

// Validate rejects an out-of-range period, but the getters have no error return,
// so they must also fail CLOSED on state that reached them anyway. Zero is the
// safe direction: a client that trusts nothing is recoverable, one that trusts
// forever is not. A wrapped conversion would produce a large NEGATIVE duration,
// which is what this guards.
func TestClientStateDurations_FailClosedOnOverflow(t *testing.T) {
	cs := validClientState()
	cs.TrustingPeriod = math.MaxUint64
	cs.MaxClockDrift = math.MaxUint64

	if got := cs.TrustingPeriodDuration(); got != 0 {
		t.Errorf("overflowing trusting period = %s, want 0", got)
	}
	if got := cs.MaxClockDriftDuration(); got != 0 {
		t.Errorf("overflowing clock drift = %s, want 0", got)
	}
}

// Same property for the consensus timestamp: saturate into the far future, never
// wrap to a pre-epoch date. MaxUint64 nanoseconds wraps to -1, i.e. 1969, which
// reads as comfortably older than the trusted state and passes every freshness
// check.
func TestTrustedTimestamp_SaturatesRatherThanWraps(t *testing.T) {
	cs := &types.ConsensusState{
		Timestamp:  math.MaxUint64,
		StateRoot:  common.Hash{}.Bytes(),
		Validators: [][]byte{common.Address{}.Bytes()},
	}
	got := cs.Trusted(1).Timestamp
	if got.Year() < 2262 {
		t.Errorf("overflowing timestamp wrapped to %s, want a far-future saturation", got)
	}
}

// A header that has been verified becomes the next consensus state, and that
// consensus state must convert back into exactly the trusted state the core takes.
// This is the seam between the generated protos and the version-independent core,
// so a mistake here is silent.
func TestConsensusStateRoundTrip(t *testing.T) {
	keys := genKeys(t, 3)
	h := sealedHeaderAt(t, keys, 2, 77, 1_700_000_000)

	cs, err := types.NewConsensusState(h)
	if err != nil {
		t.Fatalf("NewConsensusState: %v", err)
	}
	if err := cs.ValidateBasic(); err != nil {
		t.Fatalf("generated consensus state is invalid: %v", err)
	}

	// Besu seconds must arrive as nanoseconds.
	if cs.Timestamp != 1_700_000_000*uint64(time.Second) {
		t.Errorf("timestamp = %d, want %d", cs.Timestamp, 1_700_000_000*uint64(time.Second))
	}
	if cs.Root() != h.Root {
		t.Errorf("state root = %s, want %s", cs.Root(), h.Root)
	}

	trusted := cs.Trusted(77)
	if trusted.Height != 77 {
		t.Errorf("height = %d, want 77", trusted.Height)
	}
	if !trusted.Timestamp.Equal(time.Unix(1_700_000_000, 0).UTC()) {
		t.Errorf("timestamp = %s, want %s", trusted.Timestamp, time.Unix(1_700_000_000, 0).UTC())
	}

	want := validatorsOf(keys)
	if len(trusted.Validators) != len(want) {
		t.Fatalf("got %d validators, want %d", len(trusted.Validators), len(want))
	}
	for i := range want {
		if trusted.Validators[i] != want[i] {
			t.Errorf("validator %d = %s, want %s", i, trusted.Validators[i], want[i])
		}
	}
}

// The full loop the client runs each update: verify against the stored state, then
// store what the verified header carries.
func TestVerifyThenAdvance(t *testing.T) {
	keys := genKeys(t, 4)

	genesis := sealedHeaderAt(t, keys, 3, 10, 1_000)
	stored, err := types.NewConsensusState(genesis)
	if err != nil {
		t.Fatalf("NewConsensusState: %v", err)
	}

	next := sealedHeaderAt(t, keys, 3, 11, 1_002)
	if err := types.VerifyHeader(
		stored.Trusted(10), next, time.Unix(1_002, 0).UTC(),
		14*24*time.Hour, 10*time.Second,
	); err != nil {
		t.Fatalf("header should verify against the stored state: %v", err)
	}

	advanced, err := types.NewConsensusState(next)
	if err != nil {
		t.Fatalf("NewConsensusState: %v", err)
	}
	if advanced.Root() != next.Root {
		t.Errorf("advanced root = %s, want %s", advanced.Root(), next.Root)
	}
}

func TestConsensusStateValidate_Rejects(t *testing.T) {
	base := func() *types.ConsensusState {
		return &types.ConsensusState{
			Timestamp:  1,
			StateRoot:  common.Hash{}.Bytes(),
			Validators: [][]byte{common.Address{}.Bytes()},
		}
	}

	for name, mutate := range map[string]func(*types.ConsensusState){
		"zero timestamp":   func(cs *types.ConsensusState) { cs.Timestamp = 0 },
		"short state root": func(cs *types.ConsensusState) { cs.StateRoot = []byte{0x01} },
		"no validators":    func(cs *types.ConsensusState) { cs.Validators = nil },
		"short validator":  func(cs *types.ConsensusState) { cs.Validators = [][]byte{{0x01}} },
		"timestamp overflows int64 nanos": func(cs *types.ConsensusState) {
			cs.Timestamp = math.MaxUint64
		},
	} {
		t.Run(name, func(t *testing.T) {
			cs := base()
			mutate(cs)
			if err := cs.ValidateBasic(); !errors.Is(err, types.ErrInvalidConsensusState) {
				t.Errorf("want ErrInvalidConsensusState, got %v", err)
			}
		})
	}
}
