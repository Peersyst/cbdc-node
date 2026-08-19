package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/client/tx"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/peersyst/cbdc-node/x/cbdc/types"
)

const (
	flagAddress = "address"
	flagAmount  = "amount"
)

// GetTxCmd returns hand-written tx commands for x/cbdc. autocli cannot
// generate working mint/burn commands here: its Coin flag builds a
// cosmossdk.io/api (pulsar) Coin, while this module has no pulsar codegen so
// its messages resolve to dynamicpb, and proto.Merge across the two
// descriptor families panics with "field descriptor does not belong to this
// message". Providing a custom tx command makes autocli use it instead.
func GetTxCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:                        types.ModuleName,
		Short:                      fmt.Sprintf("%s transactions subcommands", types.ModuleName),
		DisableFlagParsing:         true,
		SuggestionsMinimumDistance: 2,
		RunE:                       client.ValidateCmd,
	}

	cmd.AddCommand(CmdMint(), CmdBurn())

	return cmd
}

// CmdMint returns the command to mint CBDC tokens to an address.
func CmdMint() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mint --address [address] --amount [coin]",
		Short: "Mint CBDC tokens and send them to an address",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clientCtx, address, amount, err := mintBurnArgs(cmd)
			if err != nil {
				return err
			}
			msg := &types.MsgMint{
				Owner:   clientCtx.GetFromAddress().String(),
				Address: address,
				Amount:  amount,
			}
			return tx.GenerateOrBroadcastTxCLI(clientCtx, cmd.Flags(), msg)
		},
	}

	addMintBurnFlags(cmd)

	return cmd
}

// CmdBurn returns the command to burn CBDC tokens from an address.
func CmdBurn() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "burn --address [address] --amount [coin]",
		Short: "Burn CBDC tokens from an address",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clientCtx, address, amount, err := mintBurnArgs(cmd)
			if err != nil {
				return err
			}
			msg := &types.MsgBurn{
				Owner:   clientCtx.GetFromAddress().String(),
				Address: address,
				Amount:  amount,
			}
			return tx.GenerateOrBroadcastTxCLI(clientCtx, cmd.Flags(), msg)
		},
	}

	addMintBurnFlags(cmd)

	return cmd
}

// addMintBurnFlags keeps the flag names identical to the ones the autocli
// command advertised (--address / --amount) so existing invocations keep
// working.
func addMintBurnFlags(cmd *cobra.Command) {
	cmd.Flags().String(flagAddress, "", "address to mint to / burn from")
	cmd.Flags().String(flagAmount, "", "amount, e.g. 1000acbdc")
	flags.AddTxFlagsToCmd(cmd)
	_ = cmd.MarkFlagRequired(flagAddress)
	_ = cmd.MarkFlagRequired(flagAmount)
}

func mintBurnArgs(cmd *cobra.Command) (client.Context, string, sdk.Coin, error) {
	clientCtx, err := client.GetClientTxContext(cmd)
	if err != nil {
		return client.Context{}, "", sdk.Coin{}, err
	}
	address, err := cmd.Flags().GetString(flagAddress)
	if err != nil {
		return client.Context{}, "", sdk.Coin{}, err
	}
	amountStr, err := cmd.Flags().GetString(flagAmount)
	if err != nil {
		return client.Context{}, "", sdk.Coin{}, err
	}
	amount, err := sdk.ParseCoinNormalized(amountStr)
	if err != nil {
		return client.Context{}, "", sdk.Coin{}, fmt.Errorf("invalid --amount %q: %w", amountStr, err)
	}
	return clientCtx, address, amount, nil
}
