// mkclient emits the 07-tendermint client_state.json / consensus_state.json
// pair that `cbdcd tx ibc client create` expects, built from a live
// counterparty node. Hand-writing these is error prone, mostly because of the
// ics23 proof specs.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	commitmenttypes "github.com/cosmos/ibc-go/v10/modules/core/23-commitment/types"
	ibctm "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"
)

const (
	defaultTrustingPeriod = 14 * 24 * time.Hour // must be < unbonding period (21d in the devnet)
	unbondingTime         = 21 * 24 * time.Hour
	maxClockDrift         = 20 * time.Second
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: mkclient <counterparty-rpc-url> <out-dir> [trusting-period-seconds]")
		os.Exit(1)
	}
	rpcURL, outDir := os.Args[1], os.Args[2]
	trustingPeriod := defaultTrustingPeriod
	if len(os.Args) > 3 {
		secs, err := strconv.Atoi(os.Args[3])
		must(err)
		trustingPeriod = time.Duration(secs) * time.Second
	}
	ctx := context.Background()

	c, err := rpchttp.New(rpcURL, "/websocket")
	must(err)

	status, err := c.Status(ctx)
	must(err)
	chainID := status.NodeInfo.Network
	height := status.SyncInfo.LatestBlockHeight

	commit, err := c.Commit(ctx, &height)
	must(err)
	header := commit.Header

	revision := clienttypes.ParseChainID(chainID)

	clientState := ibctm.NewClientState(
		chainID,
		ibctm.DefaultTrustLevel,
		trustingPeriod,
		unbondingTime,
		maxClockDrift,
		clienttypes.NewHeight(revision, uint64(height)),
		commitmenttypes.GetSDKSpecs(),
		[]string{"upgrade", "upgradedIBCState"},
	)
	consensusState := ibctm.NewConsensusState(
		header.Time,
		commitmenttypes.NewMerkleRoot(header.AppHash),
		header.NextValidatorsHash,
	)

	registry := codectypes.NewInterfaceRegistry()
	ibctm.RegisterInterfaces(registry)
	cdc := codec.NewProtoCodec(registry)

	csJSON, err := cdc.MarshalInterfaceJSON(clientState)
	must(err)
	consJSON, err := cdc.MarshalInterfaceJSON(consensusState)
	must(err)

	must(os.MkdirAll(outDir, 0o755))
	must(os.WriteFile(filepath.Join(outDir, "client_state.json"), csJSON, 0o644))
	must(os.WriteFile(filepath.Join(outDir, "consensus_state.json"), consJSON, 0o644))

	fmt.Printf("%s  revision=%d height=%d  -> %s\n", chainID, revision, height, outDir)
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
