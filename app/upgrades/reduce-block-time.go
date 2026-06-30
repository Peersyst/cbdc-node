package appupgrades

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	upgradetypes "cosmossdk.io/x/upgrade/types"
	cmtcfg "github.com/cometbft/cometbft/config"
	"github.com/cosmos/cosmos-sdk/types/module"
)

var (
	mu     sync.Mutex
	config *cmtcfg.Config
)

func RegisterCometConfig(cfg *cmtcfg.Config) {
	mu.Lock()
	defer mu.Unlock()

	config = cfg
}

func ReduceBlockTime(_ context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
	mu.Lock()
	defer mu.Unlock()

	if config == nil || config.Consensus == nil {
		return fromVM, nil
	}

	config.Consensus.TimeoutCommit = 500 * time.Millisecond

	// Persist for future restarts.
	cmtcfg.WriteConfigFile(
		filepath.Join(config.RootDir, "config", "config.toml"),
		config,
	)

	return fromVM, nil
}

func IncreaseBlockTime(_ context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
	mu.Lock()
	defer mu.Unlock()

	if config == nil || config.Consensus == nil {
		return fromVM, nil
	}

	config.Consensus.TimeoutCommit = 5 * time.Second

	// Persist for future restarts.
	cmtcfg.WriteConfigFile(
		filepath.Join(config.RootDir, "config", "config.toml"),
		config,
	)

	return fromVM, nil
}
