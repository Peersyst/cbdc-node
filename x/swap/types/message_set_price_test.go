package types

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/peersyst/cbdc-node/testutil/sample"
	"github.com/stretchr/testify/require"
)

func TestMsgSetPrice_ValidateBasic(t *testing.T) {
	rate := math.LegacyMustNewDecFromStr("0.04")

	tt := []struct {
		name      string
		msg       MsgSetPrice
		expectErr bool
	}{
		{
			name: "valid",
			msg:  MsgSetPrice{Sender: sample.AccAddress(), FromDenom: "mhnl", ToDenom: "uusd", Price: rate},
		},
		{
			name:      "invalid sender",
			msg:       MsgSetPrice{Sender: "invalid", FromDenom: "mhnl", ToDenom: "uusd", Price: rate},
			expectErr: true,
		},
		{
			name:      "invalid from denom",
			msg:       MsgSetPrice{Sender: sample.AccAddress(), FromDenom: "!!", ToDenom: "uusd", Price: rate},
			expectErr: true,
		},
		{
			name:      "invalid to denom",
			msg:       MsgSetPrice{Sender: sample.AccAddress(), FromDenom: "mhnl", ToDenom: "!!", Price: rate},
			expectErr: true,
		},
		{
			name:      "same denom",
			msg:       MsgSetPrice{Sender: sample.AccAddress(), FromDenom: "mhnl", ToDenom: "mhnl", Price: rate},
			expectErr: true,
		},
		{
			name:      "zero price",
			msg:       MsgSetPrice{Sender: sample.AccAddress(), FromDenom: "mhnl", ToDenom: "uusd", Price: math.LegacyZeroDec()},
			expectErr: true,
		},
		{
			name:      "negative price",
			msg:       MsgSetPrice{Sender: sample.AccAddress(), FromDenom: "mhnl", ToDenom: "uusd", Price: math.LegacyMustNewDecFromStr("-1")},
			expectErr: true,
		},
		{
			// a Dec left unset has a nil internal value; IsPositive would panic on it
			name:      "nil price",
			msg:       MsgSetPrice{Sender: sample.AccAddress(), FromDenom: "mhnl", ToDenom: "uusd"},
			expectErr: true,
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.msg.ValidateBasic()
			if tc.expectErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestGenesisState_Validate(t *testing.T) {
	rate := math.LegacyMustNewDecFromStr("0.04")

	t.Run("default is valid", func(t *testing.T) {
		require.NoError(t, DefaultGenesis().Validate())
	})

	// A pair is quoted once and the reverse is derived, so the same two denoms in
	// the opposite order is the same entry, not a second one. Genesis carrying
	// both would start the chain with two rates that can contradict each other.
	t.Run("reverse direction of a pair rejected", func(t *testing.T) {
		gs := GenesisState{Prices: []Price{
			NewPrice("mhnl", "uusd", rate),
			NewPrice("uusd", "mhnl", math.LegacyMustNewDecFromStr("25")),
		}}
		require.ErrorIs(t, gs.Validate(), ErrDuplicatePair)
	})

	t.Run("unrelated pairs sharing a denom are allowed", func(t *testing.T) {
		gs := GenesisState{Prices: []Price{
			NewPrice("mhnl", "uusd", rate),
			NewPrice("mhnl", "ubrl", math.LegacyMustNewDecFromStr("0.4")),
		}}
		require.NoError(t, gs.Validate())
	})

	t.Run("duplicate pair rejected", func(t *testing.T) {
		gs := GenesisState{Prices: []Price{
			NewPrice("mhnl", "uusd", rate),
			NewPrice("mhnl", "uusd", math.LegacyMustNewDecFromStr("0.05")),
		}}
		require.ErrorIs(t, gs.Validate(), ErrDuplicatePair)
	})

	t.Run("invalid entry rejected", func(t *testing.T) {
		gs := GenesisState{Prices: []Price{NewPrice("mhnl", "mhnl", rate)}}
		require.ErrorIs(t, gs.Validate(), ErrSameDenom)
	})
}

func TestMsgSwap_ValidateBasic(t *testing.T) {
	addr := sample.AccAddress()

	tt := []struct {
		name      string
		msg       MsgSwap
		expectErr bool
	}{
		{
			name: "valid",
			msg:  MsgSwap{Sender: addr, Address: addr, FromDenom: "uusd", ToDenom: "mhnl"},
		},
		{
			name:      "address is not the signer",
			msg:       MsgSwap{Sender: addr, Address: sample.AccAddress(), FromDenom: "uusd", ToDenom: "mhnl"},
			expectErr: true,
		},
		{
			name:      "invalid sender",
			msg:       MsgSwap{Sender: "invalid", Address: addr, FromDenom: "uusd", ToDenom: "mhnl"},
			expectErr: true,
		},
		{
			name:      "invalid from denom",
			msg:       MsgSwap{Sender: addr, Address: addr, FromDenom: "!!", ToDenom: "mhnl"},
			expectErr: true,
		},
		{
			name:      "same denom",
			msg:       MsgSwap{Sender: addr, Address: addr, FromDenom: "mhnl", ToDenom: "mhnl"},
			expectErr: true,
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.msg.ValidateBasic()
			if tc.expectErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
