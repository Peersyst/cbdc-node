package types_test

import (
	"crypto/ecdsa"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"

	qbfttestutil "github.com/peersyst/cbdc-node/x/qbftclient/testutil"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// TestRequiredQuorum pins the threshold to Besu's, since a divergence here either
// accepts headers Besu considers unfinal or rejects ones it finalized.
//
// Besu: BftHelpers.calculateRequiredValidatorQuorum = fastDivCeiling(2n, 3).
func TestRequiredQuorum(t *testing.T) {
	for _, tc := range []struct{ n, want int }{
		{0, 0}, {1, 1}, {2, 2}, {3, 2}, {4, 3}, {5, 4}, {6, 4}, {7, 5}, {10, 7}, {21, 14},
	} {
		if got := types.RequiredQuorum(tc.n); got != tc.want {
			t.Errorf("RequiredQuorum(%d) = %d, want %d", tc.n, got, tc.want)
		}
	}
}

// The header builders live in x/qbftclient/testutil: the light-client tests, the
// integration tests and (next) the proof constructor all need identical material,
// and a second copy of these encodings is exactly the divergence extradata.go warns
// about. These are thin aliases so the call sites below stay readable.

func genKeys(t *testing.T, n int) []*ecdsa.PrivateKey { return qbfttestutil.Keys(t, n) }

func validatorsOf(keys []*ecdsa.PrivateKey) []common.Address { return qbfttestutil.Validators(keys) }

func sealedHeader(t *testing.T, keys []*ecdsa.PrivateKey, sealCount int) *ethtypes.Header {
	return sealedHeaderAt(t, keys, sealCount, 1, 0)
}

func sealedHeaderAt(t *testing.T, keys []*ecdsa.PrivateKey, sealCount int, height, blockTime uint64) *ethtypes.Header {
	return qbfttestutil.SealedHeader(t, keys, qbfttestutil.HeaderOpts{
		Height: height, Time: blockTime, Seals: sealCount,
	})
}

func sealedHeaderCarrying(
	t *testing.T,
	signers []*ecdsa.PrivateKey,
	carried []common.Address,
	sealCount int,
	height, blockTime uint64,
) *ethtypes.Header {
	return qbfttestutil.SealedHeader(t, signers, qbfttestutil.HeaderOpts{
		Height: height, Time: blockTime, Seals: sealCount, Carried: carried,
	})
}

func TestVerifyCommitSeals_QuorumBoundary(t *testing.T) {
	keys := genKeys(t, 4) // quorum is 3
	validators := validatorsOf(keys)

	if err := types.VerifyCommitSeals(sealedHeader(t, keys, 3), validators); err != nil {
		t.Errorf("3 of 4 seals should meet quorum, got %v", err)
	}

	err := types.VerifyCommitSeals(sealedHeader(t, keys, 2), validators)
	if !errors.Is(err, types.ErrQuorumNotMet) {
		t.Errorf("2 of 4 seals should fail quorum, got %v", err)
	}
}

// A single validator is the state a freshly founded spoke starts in — the toolkit
// generates one node — so it must verify rather than trip an edge case.
func TestVerifyCommitSeals_SingleValidator(t *testing.T) {
	keys := genKeys(t, 1)
	if err := types.VerifyCommitSeals(sealedHeader(t, keys, 1), validatorsOf(keys)); err != nil {
		t.Errorf("single-validator header should verify, got %v", err)
	}
}

func TestVerifyCommitSeals_UnknownCommitter(t *testing.T) {
	keys := genKeys(t, 4)
	h := sealedHeader(t, keys, 3)

	// Trust a set that excludes one of the actual signers.
	trusted := append(validatorsOf(keys[:2]), validatorsOf(genKeys(t, 1))[0], common.Address{0x01})

	if err := types.VerifyCommitSeals(h, trusted); !errors.Is(err, types.ErrUnknownCommitter) {
		t.Errorf("seal from outside the set should be rejected, got %v", err)
	}
}

func TestVerifyCommitSeals_DuplicateSeal(t *testing.T) {
	keys := genKeys(t, 4)
	h := sealedHeader(t, keys, 3)

	extra, err := types.DecodeExtraData(h.Extra)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	// Replace the third seal with a copy of the first: still three seals, but only
	// two distinct validators.
	extra.Seals[2] = extra.Seals[0]
	if h.Extra, err = extra.Encode(); err != nil {
		t.Fatalf("encode: %v", err)
	}

	if err := types.VerifyCommitSeals(h, validatorsOf(keys)); !errors.Is(err, types.ErrDuplicateSeal) {
		t.Errorf("duplicate seal should be rejected, got %v", err)
	}
}

func TestVerifyCommitSeals_EmptyValidatorSet(t *testing.T) {
	keys := genKeys(t, 1)
	if err := types.VerifyCommitSeals(sealedHeader(t, keys, 1), nil); !errors.Is(err, types.ErrNoValidators) {
		t.Errorf("empty trusted set should be rejected, got %v", err)
	}
}

// HeaderValidators is what makes the set follow the chain: the set a verified header
// carries becomes the set trusted for the next one.
func TestHeaderValidators(t *testing.T) {
	keys := genKeys(t, 3)
	got, err := types.HeaderValidators(sealedHeader(t, keys, 2))
	if err != nil {
		t.Fatalf("HeaderValidators: %v", err)
	}

	want := validatorsOf(keys)
	if len(got) != len(want) {
		t.Fatalf("got %d validators, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("validator %d = %s, want %s", i, got[i], want[i])
		}
	}
}

// Decoding and re-encoding an untouched header must be byte-identical, or every
// hash derived from it diverges from Besu's.
func TestExtraDataRoundTrip(t *testing.T) {
	keys := genKeys(t, 4)
	original := sealedHeader(t, keys, 3).Extra

	extra, err := types.DecodeExtraData(original)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	reencoded, err := extra.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	if string(reencoded) != string(original) {
		t.Errorf("round trip changed extraData:\n got %x\nwant %x", reencoded, original)
	}
}

// A header carrying more committed seals than the trusted set has members is
// invalid by construction: QBFT gives each validator one seal and every committer
// must be a member, so at most len(validators) distinct seals can be valid.
// VerifyCommitSeals must reject such a header on the count alone, before recovering
// any signature -- this is what bounds the elliptic-curve work an attacker-supplied
// header can force (a ~1MB extraData is ~16k seals).
//
// The header here is sealed by five validators but checked against a trusted set of
// three. That the error is ErrTooManySeals and not ErrUnknownCommitter -- two of the
// five signers are outside the trusted set -- is what proves the count gate ran
// before any ecrecover.
func TestVerifyCommitSeals_TooManySeals(t *testing.T) {
	keys := genKeys(t, 5)
	trusted := validatorsOf(keys[:3])

	if err := types.VerifyCommitSeals(sealedHeader(t, keys, 5), trusted); !errors.Is(err, types.ErrTooManySeals) {
		t.Errorf("five seals against three validators should be rejected on count, got %v", err)
	}

	// The bound is inclusive: a super-quorum header where every trusted validator
	// sealed carries exactly len(validators) seals and must still verify. This
	// guards against the gate being written as >= .
	full := genKeys(t, 4)
	if err := types.VerifyCommitSeals(sealedHeader(t, full, 4), validatorsOf(full)); err != nil {
		t.Errorf("all four validators sealing should verify, got %v", err)
	}
}
