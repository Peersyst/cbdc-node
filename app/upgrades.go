package app

import (
	appupgrades "github.com/peersyst/cbdc-node/app/upgrades"
)

func (app *App) setupUpgradeHandlers() {
	app.UpgradeKeeper.SetUpgradeHandler("v0.0.2", appupgrades.ReduceBlockTime)
	app.UpgradeKeeper.SetUpgradeHandler("v0.0.3", appupgrades.ReduceBlockTime)
	app.UpgradeKeeper.SetUpgradeHandler("v0.0.4", appupgrades.ReduceBlockTime)
	app.UpgradeKeeper.SetUpgradeHandler("v0.0.5", appupgrades.ReduceBlockTime)
	app.UpgradeKeeper.SetUpgradeHandler("v0.0.6", appupgrades.ReduceBlockTime)
	app.UpgradeKeeper.SetUpgradeHandler("v0.0.7", appupgrades.ReduceBlockTime)
	app.UpgradeKeeper.SetUpgradeHandler("v0.0.8", appupgrades.ReduceBlockTime)
	app.UpgradeKeeper.SetUpgradeHandler("v0.0.9", appupgrades.ReduceBlockTime)
}
