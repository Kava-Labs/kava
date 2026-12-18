package app

import (
	"fmt"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	evmtypes "github.com/evmos/ethermint/x/evm/types"

	incentive "github.com/kava-labs/kava/x/incentive/types"
)

// runV029Upgrade is shared by the rehearsal and the eventual release handler.
// Network-specific plan names and registration belong to the caller.
func (app *App) runV029Upgrade(ctx sdk.Context, from module.VersionMap) (module.VersionMap, error) {
	versions, err := app.mm.RunMigrations(ctx, app.configurator, from)
	if err != nil {
		return nil, fmt.Errorf("run v0.29 module migrations: %w", err)
	}

	// EIP-712 signing metadata lives in EVM state, outside the Incentive store.
	params := app.evmKeeper.GetParams(ctx)
	before := len(params.EIP712AllowedMsgs)
	retired := incentive.ClaimMsgTypeURLs()
	params.EIP712AllowedMsgs = slices.DeleteFunc(params.EIP712AllowedMsgs, func(msg evmtypes.EIP712AllowedMsg) bool {
		return slices.Contains(retired, msg.MsgTypeUrl)
	})
	if len(params.EIP712AllowedMsgs) != before {
		if err := app.evmKeeper.SetParams(ctx, params); err != nil {
			return nil, fmt.Errorf("remove incentive claims from EIP-712 parameters: %w", err)
		}
	}
	return versions, nil
}
