package app

import (
	"fmt"
	"maps"
	"slices"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	dist "github.com/cosmos/cosmos-sdk/x/distribution/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"

	liquid "github.com/kava-labs/kava/x/liquid/types"
)

// Test-only proposal. The ordinary upgrade and rehearsal still leave Liquid's
// delegations untouched. Each bKAVA base unit requires one share on its own
// validator, including supply in Savings without a corresponding Earn vault.
const (
	repairEvent    = "test_bkava_repair"
	repairCapUKava = 2_000_000
)

type bkavaRepair struct {
	denom     string
	validator staking.Validator
	supply    sdkmath.Int
	before    sdk.Dec
	cost      sdkmath.Int
}

func planBKAVARepair(app *App, ctx sdk.Context) ([]bkavaRepair, sdkmath.Int, error) {
	inv, err := readBKAVACustody(app, ctx)
	if err != nil {
		return nil, sdkmath.Int{}, err
	}
	total := sdk.ZeroInt()
	var steps []bkavaRepair
	for _, denom := range slices.Sorted(maps.Keys(inv.byDenom)) {
		row := inv.byDenom[denom]
		addr, err := liquid.ParseLiquidStakingTokenDenom(denom)
		if err != nil || denom != app.liquidKeeper.GetLiquidStakingTokenDenom(addr) {
			return nil, sdkmath.Int{}, fmt.Errorf("invalid bKAVA denomination %s", denom)
		}
		v, found := app.stakingKeeper.GetValidator(ctx, addr)
		if !found || !v.Tokens.IsPositive() || !row.delegated.IsPositive() || row.delegated.GT(v.DelegatorShares) {
			return nil, sdkmath.Int{}, fmt.Errorf("invalid Liquid backing for %s", denom)
		}
		missing := sdk.NewDecFromInt(row.supply).Sub(row.delegated)
		if !missing.IsPositive() {
			continue
		}

		// Price the exact fractional gap. Round up even if the excess over
		// a whole ukava is smaller than the SDK's last decimal place.
		cost := v.TokensFromSharesRoundUp(missing).Ceil().TruncateInt()
		total = total.Add(cost)
		if total.GT(sdk.NewInt(repairCapUKava)) {
			return nil, sdkmath.Int{}, fmt.Errorf("bKAVA repair exceeds 2 KAVA cap at %s", denom)
		}
		steps = append(steps, bkavaRepair{denom, v, row.supply, row.delegated, cost})
	}
	return steps, total, nil
}

// Run both the shared migrations and the proposed repair in the same cache.
// The opening budget excludes any rewards withdrawn by staking hooks.
func bkavaRepairHandler(app *App) upgrade.UpgradeHandler {
	return func(ctx sdk.Context, _ upgrade.Plan, from module.VersionMap) (module.VersionMap, error) {
		ctx, write := ctx.CacheContext()
		backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
		opening := app.bankKeeper.SpendableCoin(ctx, backer, "ukava")
		versions, err := app.runV029Upgrade(ctx, from)
		if err != nil {
			return nil, err
		}
		steps, total, err := planBKAVARepair(app, ctx)
		if err != nil {
			return nil, err
		}
		if total.IsZero() {
			write()
			return versions, nil
		}
		if app.stakingKeeper.BondDenom(ctx) != opening.Denom {
			return nil, fmt.Errorf("bKAVA repair requires a ukava staking pool")
		}
		if !app.distrKeeper.GetDelegatorWithdrawAddr(ctx, backer).Equals(backer) {
			return nil, fmt.Errorf("unexpected Liquid reward recipient")
		}
		if total.GT(opening.Amount) {
			return nil, fmt.Errorf("need %sukava for bKAVA repair, available %s", total, opening)
		}
		// Staking pays accrued rewards to Liquid before issuing shares.
		distAddr := app.accountKeeper.GetModuleAddress(dist.ModuleName)
		before := app.bankKeeper.GetBalance(ctx, distAddr, opening.Denom)
		for _, step := range steps {
			if err := step.delegate(app, ctx, backer); err != nil {
				return nil, fmt.Errorf("repair %s: %w", step.denom, err)
			}
		}
		rewards := before.Amount.Sub(app.bankKeeper.GetBalance(ctx, distAddr, opening.Denom).Amount)
		closing := app.bankKeeper.SpendableCoin(ctx, backer, opening.Denom)
		if rewards.IsNegative() || !closing.Amount.Equal(opening.Amount.Sub(total).Add(rewards)) {
			return nil, fmt.Errorf("bKAVA repair debit does not reconcile")
		}
		write()
		return versions, nil
	}
}

func (step bkavaRepair) delegate(app *App, ctx sdk.Context, backer sdk.AccAddress) error {
	sk := app.stakingKeeper
	addr := step.validator.GetOperator()
	issued, err := sk.Delegate(ctx, backer, step.cost, staking.Unbonded, step.validator, true)
	if err != nil {
		return fmt.Errorf("delegate %sukava: %w", step.cost, err)
	}
	after, found := sk.GetDelegation(ctx, backer, addr)
	if !found || !after.Shares.Equal(step.before.Add(issued)) {
		return fmt.Errorf("unexpected delegation after repair")
	}
	excess := after.Shares.Sub(sdk.NewDecFromInt(step.supply))
	if excess.IsNegative() || !app.bankKeeper.GetSupply(ctx, step.denom).Amount.Equal(step.supply) {
		return fmt.Errorf("uncovered or changed supply")
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(repairEvent,
		sdk.NewAttribute("denom", step.denom),
		sdk.NewAttribute("supply", step.supply.String()),
		sdk.NewAttribute("before", step.before.String()),
		sdk.NewAttribute("cost", step.cost.String()),
		sdk.NewAttribute("issued", issued.String()),
		sdk.NewAttribute("after", after.Shares.String()),
		sdk.NewAttribute("excess", excess.String()),
	))
	return nil
}
