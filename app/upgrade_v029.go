package app

import (
	"fmt"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	paramtypes "github.com/cosmos/cosmos-sdk/x/params/types"
	evmtypes "github.com/evmos/ethermint/x/evm/types"

	bep3v2 "github.com/kava-labs/kava/x/bep3/migrations/v2"
	bep3 "github.com/kava-labs/kava/x/bep3/types"
	"github.com/kava-labs/kava/x/committee"
	committeetypes "github.com/kava-labs/kava/x/committee/types"
	earn "github.com/kava-labs/kava/x/earn/types"
	incentive "github.com/kava-labs/kava/x/incentive/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	router "github.com/kava-labs/kava/x/router/types"
	savings "github.com/kava-labs/kava/x/savings/types"
	swapv2 "github.com/kava-labs/kava/x/swap/migrations/v2"
	"github.com/kava-labs/kava/x/swap/settlement"
	swap "github.com/kava-labs/kava/x/swap/types"
)

// runV029Upgrade is shared by the rehearsal and the eventual release handler.
// The caller supplies the network's verified funding and registers the plan.
func (app *App) runV029Upgrade(
	ctx sdk.Context, from module.VersionMap, funding liquidRewardFunding,
) (module.VersionMap, error) {
	ctx, commit := ctx.CacheContext()
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
	opening := app.bankKeeper.SpendableCoin(ctx, backer, "ukava")

	versions, err := app.migrateV029(ctx, from)
	if err != nil {
		return nil, err
	}
	if err := app.repairBKAVABacking(ctx, backer, opening, funding); err != nil {
		return nil, fmt.Errorf("repair bKAVA backing: %w", err)
	}
	commit()
	return versions, nil
}

func (app *App) migrateV029(ctx sdk.Context, from module.VersionMap) (module.VersionMap, error) {
	if err := bep3v2.CheckVersion(ctx, from[bep3.ModuleName], ctx.KVStore(app.keys[bep3.StoreKey]),
		ctx.KVStore(app.keys[paramtypes.StoreKey]), app.accountKeeper); err != nil {
		return nil, fmt.Errorf("verify BEP3 upgrade state: %w", err)
	}
	// The SDK initializes a missing module from genesis and skips migrations
	// for a newer version. Either would bypass Committee permission cleanup.
	if v := from[committeetypes.ModuleName]; v == 0 || v > committee.ConsensusVersion {
		return nil, fmt.Errorf("unexpected Committee consensus version %d", v)
	}
	key := app.keys[swap.StoreKey]
	if err := swapv2.CheckVersion(ctx, from[swap.ModuleName], ctx.KVStore(key),
		ctx.KVStore(app.keys[paramtypes.StoreKey]), app.accountKeeper, app.bankKeeper); err != nil {
		return nil, fmt.Errorf("verify Swap upgrade state: %w", err)
	}
	if from[swap.ModuleName] == 1 {
		// Final token votes use opening balances. The registered Committee
		// migration will find no token committees left to close.
		if err := app.committeeKeeper.RetireTokenCommittees(ctx, app.bankKeeper); err != nil {
			return nil, fmt.Errorf("retire token committees: %w", err)
		}
		if err := settlement.SettlePools(ctx, key, app.appCodec, app.accountKeeper, app.bankKeeper); err != nil {
			return nil, fmt.Errorf("settle Swap: %w", err)
		}
	}

	versions, err := app.mm.RunMigrations(ctx, app.configurator, from)
	if err != nil {
		return nil, fmt.Errorf("run v0.29 module migrations: %w", err)
	}

	// EIP-712 signing metadata lives in EVM state. Preserve the order and
	// signing fields of all messages that remain available.
	params := app.evmKeeper.GetParams(ctx)
	before := len(params.EIP712AllowedMsgs)
	retired := append(incentive.ClaimMsgTypeURLs(),
		sdk.MsgTypeURL(&liquid.MsgMintDerivative{}),
		sdk.MsgTypeURL(&router.MsgMintDeposit{}),
		sdk.MsgTypeURL(&router.MsgDelegateMintDeposit{}),
		sdk.MsgTypeURL(&earn.MsgDeposit{}),
		sdk.MsgTypeURL(&savings.MsgDeposit{}),
		sdk.MsgTypeURL(&bep3.MsgCreateAtomicSwap{}),
		sdk.MsgTypeURL(&bep3.MsgClaimAtomicSwap{}),
		sdk.MsgTypeURL(&bep3.MsgRefundAtomicSwap{}),
		sdk.MsgTypeURL(&swap.MsgDeposit{}),
		sdk.MsgTypeURL(&swap.MsgWithdraw{}),
		sdk.MsgTypeURL(&swap.MsgSwapExactForTokens{}),
		sdk.MsgTypeURL(&swap.MsgSwapForExactTokens{}),
	)
	params.EIP712AllowedMsgs = slices.DeleteFunc(params.EIP712AllowedMsgs, func(msg evmtypes.EIP712AllowedMsg) bool {
		return slices.Contains(retired, msg.MsgTypeUrl)
	})
	// Enable the new wallet exit on networks that already accept typed
	// signatures for Liquid burns. A disabled allowlist stays disabled.
	changed := len(params.EIP712AllowedMsgs) != before
	unbond := burnUndelegateSigning()
	if params.EIP712AllowedMsgFromMsgType(sdk.MsgTypeURL(&liquid.MsgBurnDerivative{})) != nil &&
		params.EIP712AllowedMsgFromMsgType(unbond.MsgTypeUrl) == nil {
		params.EIP712AllowedMsgs = append(params.EIP712AllowedMsgs, unbond)
		changed = true
	}
	if changed {
		if err := app.evmKeeper.SetParams(ctx, params); err != nil {
			return nil, fmt.Errorf("update EIP-712 signing parameters: %w", err)
		}
	}
	return versions, nil
}

func burnUndelegateSigning() evmtypes.EIP712AllowedMsg {
	return evmtypes.EIP712AllowedMsg{
		MsgTypeUrl:       sdk.MsgTypeURL(&liquid.MsgBurnUndelegate{}),
		MsgValueTypeName: "MsgValueBurnUndelegate",
		ValueTypes: []evmtypes.EIP712MsgAttrType{
			{Name: "sender", Type: "string"},
			{Name: "validator", Type: "string"},
			{Name: "amount", Type: "Coin"},
		},
	}
}
