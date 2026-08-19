package types

import (
	"testing"

	"github.com/peersyst/cbdc-node/testutil/sample"
	"github.com/stretchr/testify/require"
)

func TestParams_Validate(t *testing.T) {
	tt := []struct {
		name      string
		owner     string
		paused    bool
		expectErr bool
	}{
		{name: "empty owner is rejected", owner: "", expectErr: true},
		{name: "valid bech32 owner", owner: sample.AccAddress(), expectErr: false},
		{name: "malformed owner", owner: "not-an-address", expectErr: true},
		{name: "paused is valid", owner: sample.AccAddress(), paused: true, expectErr: false},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			params := NewParams(tc.owner, tc.paused)
			err := params.Validate()
			if tc.expectErr {
				require.ErrorIs(t, err, ErrInvalidOwner)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// The pause list is what governance edits during an incident, so a proposal that
// reads as pausing something must actually do it. Empty and duplicate entries are
// rejected because both would make a proposal misleading.
func TestValidatePausedIBCClients(t *testing.T) {
	valid := func(clients ...string) *Params {
		p := NewParams(sample.AccAddress(), false, clients...)
		return &p
	}

	if err := valid().Validate(); err != nil {
		t.Errorf("an empty pause list is the default and must be valid: %v", err)
	}
	if err := valid("qbft-0", "qbft-1").Validate(); err != nil {
		t.Errorf("distinct client ids must be valid: %v", err)
	}
	if err := valid("qbft-0", "").Validate(); err == nil {
		t.Error("an empty client id must be rejected")
	}
	if err := valid("qbft-0", "qbft-0").Validate(); err == nil {
		t.Error("a duplicate client id must be rejected")
	}
}

func TestIsIBCClientPaused(t *testing.T) {
	p := NewParams(sample.AccAddress(), false, "qbft-0")

	if !p.IsIBCClientPaused("qbft-0") {
		t.Error("a listed client must report paused")
	}
	if p.IsIBCClientPaused("qbft-1") {
		t.Error("an unlisted client must not be paused — a pause is per corridor")
	}
	if DefaultParams().IsIBCClientPaused("qbft-0") {
		t.Error("nothing may be paused by default")
	}
}
