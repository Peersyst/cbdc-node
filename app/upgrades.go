package app

import (
	"errors"

	upgradetypes "cosmossdk.io/x/upgrade/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	appupgrades "github.com/peersyst/cbdc-node/app/upgrades"
)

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
