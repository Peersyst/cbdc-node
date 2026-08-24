package app

import (
	"context"
	"errors"

	storetypes "cosmossdk.io/store/types"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	appupgrades "github.com/peersyst/cbdc-node/app/upgrades"
	swaptypes "github.com/peersyst/cbdc-node/x/swap/types"
)

// UpgradeNameIBCV2 is the on-chain upgrade name that activates IBC v2 (Eureka)
// support. The binary already wires the v2 transfer stack and router in New();
// v2 state lives in the core IBC store and needs no new store key or migration,
// so this handler only runs module migrations (a no-op given no module
// consensus versions changed). It exists so the live POA chain can switch to
// the v2-capable binary through the coordinated validator-vote upgrade flow.
const UpgradeNameIBCV2 = "ibc-v2"

// UpgradeNameSwap is the on-chain upgrade name that mounts x/swap.
//
// Unlike ibc-v2 this one DOES add a store key, and a new store cannot simply
// appear under a running chain: the root store refuses to load a store whose
// version is 0 while the rest are at the current height. The store has to be
// declared through StoreUpgrades so the upgrade module creates it at the halt
// height, which is what setupStoreLoader below arranges.
const UpgradeNameSwap = "swap"

// UpgradeNameSwapPairKey re-keys x/swap prices onto one entry per denom pair.
//
// No store key is added, so no StoreLoader is needed — only the keys inside the
// swap store move. It must still run: switching binary without it strands the v1
// entries at keys nothing looks up, where GetAllPrices still reports them.
const UpgradeNameSwapPairKey = "swap-pair-key"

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

	// x/swap's own InitGenesis does not run for a module added to a live chain,
	// so RunMigrations is what registers it — and it comes up with the default
	// params, i.e. no exchange address and conversion disabled. That is the
	// intended landing state: the address is a group policy that has to be set
	// deliberately afterwards, not guessed at upgrade time.
	app.UpgradeKeeper.SetUpgradeHandler(
		UpgradeNameSwap,
		func(ctx context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
			return app.mm.RunMigrations(ctx, app.configurator, fromVM)
		},
	)

	// RunMigrations sees x/swap at consensus version 1 and runs Migrate1to2.
	app.UpgradeKeeper.SetUpgradeHandler(
		UpgradeNameSwapPairKey,
		func(ctx context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
			return app.mm.RunMigrations(ctx, app.configurator, fromVM)
		},
	)
}

// setupStoreLoader mounts stores added by a pending upgrade.
//
// Read from disk before the store is loaded, because by the time an upgrade
// handler runs the root store has already had to open every key — including the
// one the upgrade is introducing.
func (app *App) setupStoreLoader() {
	upgradeInfo, err := app.UpgradeKeeper.ReadUpgradeInfoFromDisk()
	if err != nil {
		panic(err)
	}

	if upgradeInfo.Name == UpgradeNameSwap && !app.UpgradeKeeper.IsSkipHeight(upgradeInfo.Height) {
		app.SetStoreLoader(upgradetypes.UpgradeStoreLoader(upgradeInfo.Height, &storetypes.StoreUpgrades{
			Added: []string{swaptypes.StoreKey},
		}))
	}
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
