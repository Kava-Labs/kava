package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	errorsmod "cosmossdk.io/errors"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/client/tx"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/version"

	"github.com/kava-labs/kava/x/liquid/types"
)

// GetTxCmd returns the transaction commands for this module
func GetTxCmd() *cobra.Command {
	liquidTxCmd := &cobra.Command{
		Use:                        types.ModuleName,
		Short:                      "liquid transactions subcommands",
		DisableFlagParsing:         true,
		SuggestionsMinimumDistance: 2,
		RunE:                       client.ValidateCmd,
	}

	burn := getCmdBurnDerivative()
	flags.AddTxFlagsToCmd(burn)
	liquidTxCmd.AddCommand(burn)
	return liquidTxCmd
}

func getCmdBurnDerivative() *cobra.Command {
	return &cobra.Command{
		Use:   "burn [amount]",
		Short: "burns staking derivative to redeem a delegation",
		Long:  "Burn removes some staking derivative from a user's account and converts it back to a staking delegation.",
		Example: fmt.Sprintf(
			`%s tx %s burn 10000000bkava-kavavaloper16lnfpgn6llvn4fstg5nfrljj6aaxyee9z59jqd --from <key>`, version.AppName, types.ModuleName,
		),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clientCtx, err := client.GetClientTxContext(cmd)
			if err != nil {
				return err
			}

			amount, err := sdk.ParseCoinNormalized(args[0])
			if err != nil {
				return err
			}

			valAddr, err := types.ParseLiquidStakingTokenDenom(amount.Denom)
			if err != nil {
				return errorsmod.Wrap(types.ErrInvalidDenom, err.Error())
			}

			msg := types.NewMsgBurnDerivative(clientCtx.GetFromAddress(), valAddr, amount)
			if err := msg.ValidateBasic(); err != nil {
				return err
			}
			return tx.GenerateOrBroadcastTxCLI(clientCtx, cmd.Flags(), &msg)
		},
	}
}
