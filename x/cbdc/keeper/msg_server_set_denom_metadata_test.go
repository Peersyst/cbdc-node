package keeper

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/peersyst/cbdc-node/x/cbdc/testutil"
	"github.com/peersyst/cbdc-node/x/cbdc/types"
	"github.com/stretchr/testify/require"
)

// testVoucherDenom is sha256("transfer/qbftclient-0/uusd") prefixed the way
// ibc-go derives voucher denoms; the exact hash is irrelevant here, only the
// ibc/ prefix is, because it switches the display-resolution rule under test.
const testVoucherDenom = "ibc/6490A7EAB61059BFC1CDDEB05917DD70BDF3A611654162A1A47DB930D40D8AF4"

func testVoucherMetadata() banktypes.Metadata {
	return banktypes.Metadata{
		Description: "Voucher for tUSD received over transfer/qbftclient-0/uusd",
		DenomUnits: []*banktypes.DenomUnit{
			{Denom: testVoucherDenom, Exponent: 0},
			{Denom: "uusd", Exponent: 6},
		},
		Base:    testVoucherDenom,
		Display: "uusd",
		Name:    "Test USD",
		Symbol:  "tUSD",
	}
}

func TestMsgServer_SetDenomMetadata(t *testing.T) {
	blankName := testVoucherMetadata()
	blankName.Name = ""

	// Passes banktypes Validate (display names a denom unit) but the erc20
	// precompile strips the trace and looks for a "uusd" unit, which is absent.
	unresolvableDisplay := testVoucherMetadata()
	unresolvableDisplay.Display = "transfer/qbftclient-0/uusd"
	unresolvableDisplay.DenomUnits = []*banktypes.DenomUnit{
		{Denom: testVoucherDenom, Exponent: 0},
		{Denom: "transfer/qbftclient-0/uusd", Exponent: 6},
	}
	require.NoError(t, unresolvableDisplay.Validate())

	tt := []struct {
		name        string
		authority   string
		metadata    banktypes.Metadata
		expectedErr error
		errContains string
	}{
		{
			name:        "should fail - unauthorized authority",
			authority:   testOwner,
			metadata:    testVoucherMetadata(),
			expectedErr: types.ErrUnauthorized,
		},
		{
			name:        "should fail - invalid metadata",
			authority:   testGovAuthority,
			metadata:    blankName,
			expectedErr: types.ErrInvalidMetadata,
			errContains: "name field cannot be blank",
		},
		{
			name:        "should fail - display last segment has no denom unit",
			authority:   testGovAuthority,
			metadata:    unresolvableDisplay,
			expectedErr: types.ErrInvalidMetadata,
			errContains: "display denomination not found",
		},
		{
			name:      "should pass - voucher metadata written",
			authority: testGovAuthority,
			metadata:  testVoucherMetadata(),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			var written *banktypes.Metadata
			cbdcKeeper, ctx := setupCbdcKeeper(t, func(ctx sdk.Context, bankKeeper *testutil.MockBankKeeper) {
				if tc.expectedErr == nil {
					bankKeeper.EXPECT().SetDenomMetaData(ctx, tc.metadata).
						Do(func(_ sdk.Context, m banktypes.Metadata) { written = &m }).
						Times(1)
				}
			})
			msgServer := NewMsgServerImpl(*cbdcKeeper)

			msg := &types.MsgSetDenomMetadata{
				Authority: tc.authority,
				Metadata:  tc.metadata,
			}

			_, err := msgServer.SetDenomMetadata(ctx, msg)
			if tc.expectedErr != nil {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expectedErr.Error())
				if tc.errContains != "" {
					require.Contains(t, err.Error(), tc.errContains)
				}
				return
			}

			require.NoError(t, err)
			require.NotNil(t, written)
			require.Equal(t, tc.metadata, *written)
		})
	}
}
