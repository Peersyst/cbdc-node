package keeper

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/peersyst/cbdc-node/x/cbdc/types"
	"github.com/stretchr/testify/require"
)

func TestMsgServer_UpdateParams(t *testing.T) {
	newOwner := "ethm1ef8ep2et20ja5s6r99tafld67kph72h7e0577u"

	tt := []struct {
		name        string
		authority   string
		params      types.Params
		expectedErr error
	}{
		{
			name:        "should fail - unauthorized authority",
			authority:   testOwner,
			params:      types.NewParams(newOwner, false),
			expectedErr: types.ErrUnauthorized,
		},
		{
			name:        "should fail - invalid owner",
			authority:   testGovAuthority,
			params:      types.NewParams("invalidowner", false),
			expectedErr: types.ErrInvalidOwner,
		},
		{
			name:        "should fail - empty owner",
			authority:   testGovAuthority,
			params:      types.NewParams("", false),
			expectedErr: types.ErrInvalidOwner,
		},
		{
			name:      "should pass - rotate owner",
			authority: testGovAuthority,
			params:    types.NewParams(newOwner, false),
		},
		{
			name:      "should pass - pause issuance",
			authority: testGovAuthority,
			params:    types.NewParams(newOwner, true),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			cbdcKeeper, ctx := cbdcKeeperTestSetup(t)
			msgServer := NewMsgServerImpl(*cbdcKeeper)

			msg := &types.MsgUpdateParams{
				Authority: tc.authority,
				Params:    tc.params,
			}

			_, err := msgServer.UpdateParams(ctx, msg)
			if tc.expectedErr != nil {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expectedErr.Error())
				return
			}

			require.NoError(t, err)
			got := cbdcKeeper.GetParams(ctx)
			require.Equal(t, tc.params.Owner, got.Owner)
			require.Equal(t, tc.params.IssuancePaused, got.IssuancePaused)
		})
	}
}

// A pause is only actionable if operators can see it. The enforcement point
// cannot provide that signal: app/ibc/corridorpause refuses a send by failing
// the transaction, and a failed transaction's events are discarded, so the
// governance action that writes paused_ibc_clients emits it instead. One event
// per corridor whose state actually changed, so an alarm can watch both pause
// and unpause without diffing params itself.
func TestMsgServer_UpdateParams_EmitsCorridorPauseEvents(t *testing.T) {
	const owner = "ethm1ef8ep2et20ja5s6r99tafld67kph72h7e0577u"
	const clientA, clientB = "qbftclient-0", "qbftclient-1"

	pauseEvents := func(ctx sdk.Context) map[string]string {
		out := map[string]string{}
		for _, ev := range ctx.EventManager().Events() {
			if ev.Type != types.EventTypeCorridorPause {
				continue
			}
			var id, paused string
			for _, a := range ev.Attributes {
				switch a.Key {
				case types.AttributeClientID:
					id = a.Value
				case types.AttributePaused:
					paused = a.Value
				}
			}
			out[id] = paused
		}
		return out
	}

	cbdcKeeper, ctx := cbdcKeeperTestSetup(t)
	msgServer := NewMsgServerImpl(*cbdcKeeper)
	update := func(clients ...string) map[string]string {
		ctx = ctx.WithEventManager(sdk.NewEventManager())
		_, err := msgServer.UpdateParams(ctx, &types.MsgUpdateParams{
			Authority: testGovAuthority,
			Params:    types.NewParams(owner, false, clients...),
		})
		require.NoError(t, err)
		return pauseEvents(ctx)
	}

	require.Equal(t, map[string]string{clientA: "true"}, update(clientA),
		"pausing a corridor must announce it")

	require.Equal(t, map[string]string{clientA: "false", clientB: "true"}, update(clientB),
		"a swap must announce the unpause as well as the pause")

	require.Empty(t, update(clientB),
		"an unchanged list must announce nothing -- a repeated alarm is a false alarm")

	require.Equal(t, map[string]string{clientB: "false"}, update(),
		"clearing the list must announce the all-clear")
}
