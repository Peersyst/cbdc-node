// Command sp1fixture builds an SP1 ICS07 update-client fixture from a live
// cbdc-node, in the exact shape solidity-ibc-eureka's own Rust tests consume:
//
//	{ client_state_hex, consensus_state_hex, update_client_message: { client_message_hex } }
//
// Answers SP1 spike Stage 1 (docs/ibc-v2-sp1-spike.md Q1): whether the stock
// guest program accepts cbdc-node's headers with no modification. Throwaway
// tool for that measurement.
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	cmthttp "github.com/cometbft/cometbft/rpc/client/http"
	cmttypes "github.com/cometbft/cometbft/types"
	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"
	commitmenttypes "github.com/cosmos/ibc-go/v10/modules/core/23-commitment/types"
	ibctm "github.com/cosmos/ibc-go/v10/modules/light-clients/07-tendermint"
)

func main() {
	rpc := flag.String("rpc", "tcp://127.0.0.1:26757", "cbdc-node CometBFT RPC")
	trusted := flag.Int64("trusted", 0, "trusted height (0 = latest-2)")
	target := flag.Int64("target", 0, "target height (0 = latest)")
	out := flag.String("out", "fixture.json", "output fixture path")
	flag.Parse()

	if err := run(*rpc, *trusted, *target, *out); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(rpcAddr string, trustedH, targetH int64, outPath string) error {
	ctx := context.Background()
	c, err := cmthttp.New(rpcAddr, "/websocket")
	if err != nil {
		return fmt.Errorf("rpc client: %w", err)
	}

	status, err := c.Status(ctx)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	latest := status.SyncInfo.LatestBlockHeight
	chainID := status.NodeInfo.Network
	if targetH == 0 {
		targetH = latest
	}
	if trustedH == 0 {
		trustedH = targetH - 2
	}
	if trustedH < 1 {
		return fmt.Errorf("need at least 3 blocks; latest=%d", latest)
	}
	fmt.Printf("chain-id=%s latest=%d trusted=%d target=%d\n", chainID, latest, trustedH, targetH)

	// The proposed header: signed header + the validator set that signed it.
	targetCommit, err := c.Commit(ctx, &targetH)
	if err != nil {
		return fmt.Errorf("commit(%d): %w", targetH, err)
	}
	targetVals, err := valSet(ctx, c, targetH, targetCommit.Header.ProposerAddress)
	if err != nil {
		return fmt.Errorf("validators(%d): %w", targetH, err)
	}

	// TrustedValidators must hash to the trusted consensus state's
	// NextValidatorsHash, which is the set for trustedHeight+1 -- not
	// trustedHeight. Getting this wrong is a silent verification failure.
	trustedNext := trustedH + 1
	trustedCommit, err := c.Commit(ctx, &trustedH)
	if err != nil {
		return fmt.Errorf("commit(%d): %w", trustedH, err)
	}
	trustedVals, err := valSet(ctx, c, trustedNext, trustedCommit.Header.ProposerAddress)
	if err != nil {
		return fmt.Errorf("validators(%d): %w", trustedNext, err)
	}

	revision := clienttypes.ParseChainID(chainID)
	fmt.Printf("revision number parsed from chain-id: %d\n", revision)

	targetValsProto, err := targetVals.ToProto()
	if err != nil {
		return fmt.Errorf("target valset proto: %w", err)
	}
	trustedValsProto, err := trustedVals.ToProto()
	if err != nil {
		return fmt.Errorf("trusted valset proto: %w", err)
	}

	header := &ibctm.Header{
		SignedHeader: targetCommit.SignedHeader.ToProto(),
		ValidatorSet: targetValsProto,
		//nolint:gosec // height read from a live node moments earlier
		TrustedHeight:     clienttypes.NewHeight(revision, uint64(trustedH)),
		TrustedValidators: trustedValsProto,
	}

	// DEC-8's periods. The 14-day trusting period is only expressible because
	// the chain's unbonding_time is 21 days.
	clientState := ibctm.NewClientState(
		chainID,
		ibctm.DefaultTrustLevel, // 1/3
		14*24*time.Hour,         // trusting period  -- DEC-8
		21*24*time.Hour,         // unbonding period -- DEC-8
		10*time.Second,          // max clock drift
		//nolint:gosec // height read from a live node moments earlier
		clienttypes.NewHeight(revision, uint64(targetH)),
		commitmenttypes.GetSDKSpecs(),
		[]string{"upgrade", "upgradedIBCState"},
	)

	consensusState := ibctm.NewConsensusState(
		trustedCommit.Header.Time,
		commitmenttypes.NewMerkleRoot(trustedCommit.Header.AppHash),
		trustedCommit.Header.NextValidatorsHash,
	)

	hdrBz, err := header.Marshal()
	if err != nil {
		return fmt.Errorf("marshal header: %w", err)
	}
	csBz, err := clientState.Marshal()
	if err != nil {
		return fmt.Errorf("marshal client state: %w", err)
	}
	consBz, err := consensusState.Marshal()
	if err != nil {
		return fmt.Errorf("marshal consensus state: %w", err)
	}

	// Report what the fixture actually contains, so a failure downstream can be
	// attributed to the data or to the verifier rather than guessed at.
	fmt.Printf("validators at target: %d (total power %d)\n",
		len(targetVals.Validators), targetVals.TotalVotingPower())
	for _, v := range targetVals.Validators {
		fmt.Printf("  %s  power=%d  keytype=%s\n", v.Address, v.VotingPower, v.PubKey.Type())
	}
	signed := 0
	for _, s := range targetCommit.Commit.Signatures {
		if s.BlockIDFlag == cmttypes.BlockIDFlagCommit {
			signed++
		}
	}
	fmt.Printf("commit signatures present: %d/%d\n", signed, len(targetCommit.Commit.Signatures))
	fmt.Printf("header bytes=%d client_state bytes=%d consensus_state bytes=%d\n",
		len(hdrBz), len(csBz), len(consBz))

	fixture := map[string]any{
		"client_state_hex":    hex.EncodeToString(csBz),
		"consensus_state_hex": hex.EncodeToString(consBz),
		"update_client_message": map[string]any{
			"client_message_hex": hex.EncodeToString(hdrBz),
		},
		"_meta": map[string]any{
			"chain_id":        chainID,
			"trusted_height":  trustedH,
			"target_height":   targetH,
			"revision_number": revision,
			"validators":      len(targetVals.Validators),
			"total_power":     targetVals.TotalVotingPower(),
		},
	}
	bz, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, bz, 0o600); err != nil {
		return err
	}
	fmt.Printf("wrote %s\n", outPath)
	return nil
}

// valSet pages through the validators at h and returns them as a CometBFT
// ValidatorSet with the proposer set from the block header, which is what the
// proto form carries.
func valSet(ctx context.Context, c *cmthttp.HTTP, h int64, proposer cmttypes.Address) (*cmttypes.ValidatorSet, error) {
	var all []*cmttypes.Validator
	page, perPage := 1, 100
	for {
		res, err := c.Validators(ctx, &h, &page, &perPage)
		if err != nil {
			return nil, err
		}
		all = append(all, res.Validators...)
		if len(all) >= res.Total {
			break
		}
		page++
	}
	vs := cmttypes.NewValidatorSet(all)
	if _, val := vs.GetByAddress(proposer); val != nil {
		vs.Proposer = val
	}
	return vs, nil
}
