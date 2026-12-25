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

	liquidTxCmd.AddCommand(newBurnCmd(false), newBurnCmd(true))
	return liquidTxCmd
}

func newBurnCmd(undelegate bool) *cobra.Command {
	action, description := "burn", "Burn wallet derivatives to restore a staking delegation"
	if undelegate {
		action, description = "burn-undelegate", "Burn wallet derivatives and start unbonding the restored shares"
	}
	cmd := &cobra.Command{
		Use:   action + " [amount]",
		Short: description,
		Example: fmt.Sprintf(
			`%s tx %s %s 10000000bkava-kavavaloper16lnfpgn6llvn4fstg5nfrljj6aaxyee9z59jqd --from <key>`,
			version.AppName, types.ModuleName, action,
		),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clientCtx, err := client.GetClientTxContext(cmd)
			if err != nil {
				return err
			}

			coin, err := sdk.ParseDecCoin(args[0])
			if err != nil {
				return err
			}
			amount, remainder := coin.TruncateDecimal()
			if !remainder.IsZero() {
				return fmt.Errorf("amount must be a whole number of derivative base units")
			}

			valAddr, err := types.ParseLiquidStakingTokenDenom(amount.Denom)
			if err != nil {
				return errorsmod.Wrap(types.ErrInvalidDenom, err.Error())
			}

			var msg sdk.Msg
			if undelegate {
				burn := types.NewMsgBurnUndelegate(clientCtx.GetFromAddress(), valAddr, amount)
				msg = &burn
			} else {
				burn := types.NewMsgBurnDerivative(clientCtx.GetFromAddress(), valAddr, amount)
				msg = &burn
			}
			if err := msg.ValidateBasic(); err != nil {
				return err
			}
			return tx.GenerateOrBroadcastTxCLI(clientCtx, cmd.Flags(), msg)
		},
	}
	flags.AddTxFlagsToCmd(cmd)
	return cmd
}
