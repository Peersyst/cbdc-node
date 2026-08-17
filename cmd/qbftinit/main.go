// Command qbftinit produces the artifact that creates a QBFT light client on
// cbdc-node: an unsigned MsgCreateClient carrying the initial trusted state read
// from the counterparty chain.
//
// The initial trusted state is the one input a light client cannot derive or
// verify — it is asserted, and everything the client ever accepts descends from it.
// So it is read from the counterparty at a height the operator names, and the tool
// prints what was trusted so the choice can be checked before it is signed.
//
// Defaults follow DEC-8: 21-day unbonding on cbdc-node, 14-day trusting period.
//
// Usage:
//
//	qbftinit --besu-rpc http://127.0.0.1:8645 --chain-id 1338 \
//	         --contract 0x... --height 1234 --signer <bech32> --out create-client.json
//
// Then sign and broadcast with cbdcd, and note the client id the tx returns.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/ethereum/go-ethereum/common"

	clienttypes "github.com/cosmos/ibc-go/v10/modules/core/02-client/types"

	"github.com/peersyst/cbdc-node/app"
	"github.com/peersyst/cbdc-node/x/qbftclient"
	"github.com/peersyst/cbdc-node/x/qbftclient/prover/besu"
	"github.com/peersyst/cbdc-node/x/qbftclient/types"
)

// DEC-8: 21-day unbonding, trusting period two thirds of it. The trusting period
// is the window a relayer heartbeat has to hit before the corridor becomes
// unrecoverable, so it is generous by design rather than by oversight.
const defaultTrustingPeriod = 14 * 24 * time.Hour

func main() {
	var (
		besuRPC  = flag.String("besu-rpc", "http://127.0.0.1:8645", "counterparty Besu JSON-RPC endpoint")
		chainID  = flag.Uint64("chain-id", 0, "counterparty EIP-155 chain id")
		contract = flag.String("contract", "", "IBC contract address on the counterparty")
		height   = flag.Uint64("height", 0, "counterparty height to trust initially; 0 is not allowed")
		trusting = flag.Duration("trusting-period", defaultTrustingPeriod, "how long a consensus state stays usable")
		drift    = flag.Duration("max-clock-drift", 10*time.Second, "how far ahead of local time a header may be")
		signer   = flag.String("signer", "", "bech32 address that will sign on cbdc-node")
		evmChain = flag.Uint64("evm-chain-id", 1449999, "cbdc-node EVM chain id, for the tx encoding config")
		gasLimit = flag.Uint64("gas", 1_000_000, "gas limit for the generated tx")
		outFile  = flag.String("out", "create-client.json", "file to write the unsigned tx to")
	)
	flag.Parse()

	if *chainID == 0 || *contract == "" || *height == 0 || *signer == "" {
		fmt.Fprintln(os.Stderr, "chain-id, contract, height and signer are all required")
		flag.Usage()
		os.Exit(2)
	}

	err := run(context.Background(), params{
		besuRPC:  *besuRPC,
		chainID:  *chainID,
		contract: common.HexToAddress(*contract),
		height:   *height,
		trusting: *trusting,
		drift:    *drift,
		signer:   *signer,
		evmChain: *evmChain,
		gasLimit: *gasLimit,
		out:      *outFile,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

type params struct {
	besuRPC  string
	chainID  uint64
	contract common.Address
	height   uint64
	trusting time.Duration
	drift    time.Duration
	signer   string
	evmChain uint64
	gasLimit uint64
	out      string
}

func run(ctx context.Context, p params) error {
	encCfg := app.MakeEncodingConfig(p.evmChain)
	clienttypes.RegisterInterfaces(encCfg.InterfaceRegistry)
	qbftclient.RegisterInterfaces(encCfg.InterfaceRegistry)

	chain, err := besu.Dial(ctx, p.besuRPC)
	if err != nil {
		return err
	}
	defer chain.Close()

	// HeaderByNumber checks that our encoding of this header hashes to what the
	// node reports, so a mismatch surfaces here — before a client is created around
	// a header we cannot reproduce.
	header, err := chain.HeaderByNumber(ctx, p.height)
	if err != nil {
		return err
	}

	consensusState, err := types.NewConsensusState(header)
	if err != nil {
		return err
	}
	if err := consensusState.ValidateBasic(); err != nil {
		return err
	}

	// p.trusting and p.drift are operator-supplied flag durations, positive by
	// construction and measured in hours; the header time comes from a node this
	// tool just read. None of the three crosses a trust boundary, which is what
	// G115 is for.
	//nolint:gosec // operator flags and a locally-read header, not wire input
	clientState := &types.ClientState{
		ChainId:            p.chainID,
		TrustingPeriod:     uint64(p.trusting / time.Second),
		MaxClockDrift:      uint64(p.drift / time.Second),
		LatestHeight:       p.height,
		IbcContractAddress: p.contract.Bytes(),
	}
	if err := clientState.Validate(); err != nil {
		return err
	}

	msg, err := clienttypes.NewMsgCreateClient(clientState, consensusState, p.signer)
	if err != nil {
		return fmt.Errorf("build MsgCreateClient: %w", err)
	}

	txBuilder := encCfg.TxConfig.NewTxBuilder()
	if err := txBuilder.SetMsgs(msg); err != nil {
		return fmt.Errorf("set msgs: %w", err)
	}
	txBuilder.SetGasLimit(p.gasLimit)

	bz, err := encCfg.TxConfig.TxJSONEncoder()(txBuilder.GetTx())
	if err != nil {
		return fmt.Errorf("encode tx: %w", err)
	}
	if err := os.WriteFile(p.out, bz, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", p.out, err)
	}

	// Print what is being trusted. This is the one input nobody can check later:
	// once the client exists, every header it accepts descends from this set.
	validators := consensusState.ValidatorAddresses()
	fmt.Printf("counterparty   chain %d, contract %s\n", p.chainID, p.contract)
	//nolint:gosec // display only, from a header this tool just read
	fmt.Printf("trusted height %d, block time %s\n", p.height, time.Unix(int64(header.Time), 0).UTC())
	fmt.Printf("state root     %s\n", consensusState.Root())
	fmt.Printf("trusting       %s (clock drift %s)\n", p.trusting, p.drift)
	fmt.Printf("validators     %d, quorum %d\n", len(validators), types.RequiredQuorum(len(validators)))
	for i, v := range validators {
		fmt.Printf("  [%d] %s\n", i, v)
	}
	if len(validators) < 4 {
		fmt.Printf("\nWARNING: %d validators tolerates 0 faults (QBFT needs n >= 3f+1).\n"+
			"         Creating a client against this chain is an explicit acceptance, not a default.\n",
			len(validators))
	}
	fmt.Printf("\nwrote unsigned MsgCreateClient to %s\n", p.out)
	return nil
}
