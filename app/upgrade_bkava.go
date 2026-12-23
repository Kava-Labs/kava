package app

import (
	"fmt"
	"strconv"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	dist "github.com/cosmos/cosmos-sdk/x/distribution/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"

	liquidkeeper "github.com/kava-labs/kava/x/liquid/keeper"
)

const (
	repairCapUKava     = 5_000_000
	repairEvent        = "bkava_backing_repaired"
	repairSummaryEvent = "bkava_backing_repair_summary"
)

// Bank does not record the origin of fungible coins. The release handler pins
// these figures from the reviewed transfer ledger at a committed height.
// Only the reward portion is eligible. Neither ordinary sends nor subsequent
// credits (including rewards withdrawn by Delegate) increase the budget.
type liquidRewardFunding struct {
	chainID      string
	height       int64
	balanceUKava int64
	rewardsUKava int64
}

func (f liquidRewardFunding) check(ctx sdk.Context, opening, cost sdkmath.Int) error {
	if cost.GT(sdkmath.NewInt(repairCapUKava)) {
		return fmt.Errorf("%sukava exceeds 5 KAVA cap", cost)
	}
	if f.chainID == "" || f.chainID != ctx.ChainID() || f.height <= 0 || f.height >= ctx.BlockHeight() ||
		f.rewardsUKava < 0 || f.rewardsUKava > f.balanceUKava {
		return fmt.Errorf("invalid Liquid reward funding for %s at %d", ctx.ChainID(), ctx.BlockHeight())
	}
	if opening.LT(sdkmath.NewInt(f.balanceUKava)) {
		return fmt.Errorf("liquid opening balance %sukava below verified %dukava", opening, f.balanceUKava)
	}
	if cost.GT(sdkmath.NewInt(f.rewardsUKava)) {
		return fmt.Errorf("need %sukava, verified Liquid rewards %dukava", cost, f.rewardsUKava)
	}
	return nil
}

// Called inside the shared upgrade cache. Plan all debits before changing
// any delegation, then reconcile the SDK hooks before committing the upgrade.
func (app *App) repairBKAVABacking(
	ctx sdk.Context, backer sdk.AccAddress, opening sdk.Coin, funding liquidRewardFunding,
) error {
	steps, total, err := app.liquidKeeper.PlanBackingRepair(ctx)
	if err != nil {
		return fmt.Errorf("plan backing repair: %w", err)
	}
	if len(steps) == 0 {
		return nil
	}
	if err := funding.check(ctx, opening.Amount, total); err != nil {
		return err
	}
	if app.stakingKeeper.BondDenom(ctx) != opening.Denom {
		return fmt.Errorf("bKAVA repair requires a ukava staking pool")
	}
	if !app.distrKeeper.GetDelegatorWithdrawAddr(ctx, backer).Equals(backer) {
		return fmt.Errorf("unexpected Liquid reward recipient")
	}
	balance := func(module string) sdkmath.Int {
		addr := app.accountKeeper.GetModuleAddress(module)
		return app.bankKeeper.GetBalance(ctx, addr, opening.Denom).Amount
	}
	distBefore := balance(dist.ModuleName)
	bonded := balance(staking.BondedPoolName)
	unbonded := balance(staking.NotBondedPoolName)
	for _, step := range steps {
		pool := staking.NotBondedPoolName
		if step.Validator.IsBonded() {
			pool = staking.BondedPoolName
			bonded = bonded.Add(step.Principal)
		} else {
			unbonded = unbonded.Add(step.Principal)
		}
		if err := app.delegateBKAVARepair(ctx, backer, step, pool); err != nil {
			return fmt.Errorf("repair %s: %w", step.Supply.Denom, err)
		}
	}
	if !balance(staking.BondedPoolName).Equal(bonded) || !balance(staking.NotBondedPoolName).Equal(unbonded) {
		return fmt.Errorf("staking pool balances do not reconcile")
	}
	rewards := distBefore.Sub(balance(dist.ModuleName))
	closing := app.bankKeeper.SpendableCoin(ctx, backer, opening.Denom)
	if rewards.IsNegative() || !closing.Amount.Equal(opening.Amount.Sub(total).Add(rewards)) {
		return fmt.Errorf("liquid balance does not reconcile")
	}

	ctx.EventManager().EmitEvent(sdk.NewEvent(repairSummaryEvent,
		sdk.NewAttribute("validators", strconv.Itoa(len(steps))),
		sdk.NewAttribute("funding_height", strconv.FormatInt(funding.height, 10)),
		sdk.NewAttribute("verified_balance_ukava", strconv.FormatInt(funding.balanceUKava, 10)),
		sdk.NewAttribute("verified_rewards_ukava", strconv.FormatInt(funding.rewardsUKava, 10)),
		sdk.NewAttribute("opening_ukava", opening.Amount.String()),
		sdk.NewAttribute("principal_ukava", total.String()),
		sdk.NewAttribute("received_rewards_ukava", rewards.String()),
		sdk.NewAttribute("closing_ukava", closing.Amount.String()),
	))
	return nil
}

func (app *App) delegateBKAVARepair(
	ctx sdk.Context, backer sdk.AccAddress, step liquidkeeper.BackingRepair, pool string,
) error {
	issued, err := app.stakingKeeper.Delegate(ctx, backer, step.Principal, staking.Unbonded, step.Validator, true)
	if err != nil {
		return fmt.Errorf("delegate %sukava: %w", step.Principal, err)
	}
	addr := step.Validator.GetOperator()
	after, found := app.stakingKeeper.GetDelegation(ctx, backer, addr)
	if !found || !after.Shares.Equal(step.Shares.Add(issued)) {
		return fmt.Errorf("unexpected delegation after repair")
	}
	excess := after.Shares.Sub(sdk.NewDecFromInt(step.Supply.Amount))
	if excess.IsNegative() || !app.bankKeeper.GetSupply(ctx, step.Supply.Denom).IsEqual(step.Supply) {
		return fmt.Errorf("uncovered or changed supply")
	}

	ctx.EventManager().EmitEvent(sdk.NewEvent(repairEvent,
		sdk.NewAttribute("validator", addr.String()),
		sdk.NewAttribute("denom", step.Supply.Denom),
		sdk.NewAttribute("funder", backer.String()),
		sdk.NewAttribute("supply", step.Supply.Amount.String()),
		sdk.NewAttribute("shares_before", step.Shares.String()),
		sdk.NewAttribute("principal_ukava", step.Principal.String()),
		sdk.NewAttribute("pool", pool),
		sdk.NewAttribute("shares_issued", issued.String()),
		sdk.NewAttribute("shares_after", after.Shares.String()),
		sdk.NewAttribute("excess_shares", excess.String()),
	))
	return nil
}
