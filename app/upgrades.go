package app

import (
	"context"
	"errors"

	upgradetypes "cosmossdk.io/x/upgrade/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	appupgrades "github.com/peersyst/cbdc-node/app/upgrades"
)

// UpgradeNameIBCV2 is the on-chain upgrade name that activates IBC v2 (Eureka)
// support. The binary already wires the v2 transfer stack and router in New();
// v2 state lives in the core IBC store and needs no new store key or migration,
// so this handler only runs module migrations (a no-op given no module
// consensus versions changed). It exists so the live POA chain can switch to
// the v2-capable binary through the coordinated validator-vote upgrade flow.
const UpgradeNameIBCV2 = "ibc-v2"

var rollingUpgradeHandlers = []struct {
	name    string
	handler upgradetypes.UpgradeHandler
}{
	{name: "v0.0.2", handler: appupgrades.ReduceBlockTime},
	{name: "v0.0.3", handler: appupgrades.IncreaseBlockTime},
	{name: "v0.0.4", handler: appupgrades.ReduceBlockTime},
	{name: "v0.0.5", handler: appupgrades.IncreaseBlockTime},
	{name: "v0.0.6", handler: appupgrades.ReduceBlockTime},
	{name: "v0.0.7", handler: appupgrades.IncreaseBlockTime},
	{name: "v0.0.8", handler: appupgrades.ReduceBlockTime},
	{name: "v0.0.9", handler: appupgrades.IncreaseBlockTime},
}

func (app *App) setupUpgradeHandlers() {
	app.UpgradeKeeper.SetUpgradeHandler(
		UpgradeNameIBCV2,
		func(ctx context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
			return app.mm.RunMigrations(ctx, app.configurator, fromVM)
		},
	)
}

func (app *App) setupPreBlockUpgradeHandlers(ctx sdk.Context) error {
	plan, err := app.UpgradeKeeper.GetUpgradePlan(ctx)
	hasPlan := true
	if errors.Is(err, upgradetypes.ErrNoUpgradePlanFound) {
		hasPlan = false
	} else if err != nil {
		return err
	}

	for _, upgrade := range rollingUpgradeHandlers {
		doneHeight, err := app.UpgradeKeeper.GetDoneHeight(ctx, upgrade.name)
		if err != nil {
			return err
		}
		if doneHeight != 0 || (hasPlan && plan.Name == upgrade.name && plan.ShouldExecute(ctx.BlockHeight())) {
			app.UpgradeKeeper.SetUpgradeHandler(upgrade.name, upgrade.handler)
		}
	}

	return nil
}
