package app

import (
	"context"

	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/cosmos/cosmos-sdk/types/module"
)

// UpgradeNameIBCV2 is the on-chain upgrade name that activates IBC v2 (Eureka)
// support. The binary already wires the v2 transfer stack and router in New();
// v2 state lives in the core IBC store and needs no new store key or migration,
// so this handler only runs module migrations (a no-op given no module
// consensus versions changed). It exists so the live POA chain can switch to
// the v2-capable binary through the coordinated validator-vote upgrade flow.
const UpgradeNameIBCV2 = "ibc-v2"

func (app *App) setupUpgradeHandlers() {
	app.UpgradeKeeper.SetUpgradeHandler(
		UpgradeNameIBCV2,
		func(ctx context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
			return app.mm.RunMigrations(ctx, app.configurator, fromVM)
		},
	)
}
