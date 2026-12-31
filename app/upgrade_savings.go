package app

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	dist "github.com/cosmos/cosmos-sdk/x/distribution/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"

	community "github.com/kava-labs/kava/x/community/types"
	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

const (
	savingsResidualTransferred = "savings_residual_transferred"
	savingsBKAVARetired        = "savings_bkava_retired"
)

type savingsBurn struct {
	coin      sdk.Coin
	validator sdk.ValAddress
	shares    sdk.Dec
}

// Settle has already reconciled every record and returned all active
// positions. Only Earn's unmatched deposit can remain after migrations.
func (app *App) retireSavingsDeposit(ctx sdk.Context) ([]savingsBurn, error) {
	address := app.accountKeeper.GetModuleAddress
	deposits := app.savingsKeeper.GetAllDeposits(ctx)
	balances := app.bankKeeper.GetAllBalances(ctx, address(savings.ModuleName))
	if len(deposits) == 0 && balances.Empty() {
		return nil, nil
	}
	if len(deposits) != 1 || !deposits[0].Depositor.Equals(address(earn.ModuleName)) ||
		!slices.EqualFunc(deposits[0].Amount, balances, func(x, y sdk.Coin) bool {
			return x.Denom == y.Denom && x.Amount.Equal(y.Amount)
		}) {
		return nil, fmt.Errorf("unexpected residual Savings custody")
	}
	pool := address(community.ModuleName)
	acc, ok := app.accountKeeper.GetAccount(ctx, pool).(*auth.ModuleAccount)
	if !ok || acc == nil || acc.Name != community.ModuleName || acc.Validate() != nil || len(acc.Permissions) != 0 {
		return nil, fmt.Errorf("invalid Community account")
	}
	// Validate even a denomination whose entire Bank supply will disappear.
	if _, _, err := app.liquidKeeper.PlanBackingRepair(ctx); err != nil {
		return nil, fmt.Errorf("validate original supply: %w", err)
	}
	backer := address(liquid.ModuleName)
	var burns []savingsBurn
	for _, coin := range deposits[0].Amount {
		coins := sdk.NewCoins(coin)
		if !strings.HasPrefix(coin.Denom, liquid.DefaultDerivativeDenom+liquid.DenomSeparator) {
			err := app.bankKeeper.SendCoinsFromModuleToModule(ctx, savings.ModuleName, community.ModuleName, coins)
			if err != nil {
				return nil, fmt.Errorf("send residual to Community: %w", err)
			}
			ctx.EventManager().EmitEvent(sdk.NewEvent(savingsResidualTransferred,
				sdk.NewAttribute("sender", address(savings.ModuleName).String()),
				sdk.NewAttribute("depositor", address(earn.ModuleName).String()),
				sdk.NewAttribute("recipient", pool.String()),
				sdk.NewAttribute("amount", coin.String())))
			continue
		}
		val, err := liquid.ParseLiquidStakingTokenDenom(coin.Denom)
		if err != nil {
			return nil, fmt.Errorf("parse residual validator: %w", err)
		}
		d, found := app.stakingKeeper.GetDelegation(ctx, backer, val)
		if !found {
			return nil, fmt.Errorf("missing Liquid delegation for %s", coin.Denom)
		}
		other := app.bankKeeper.GetSupply(ctx, coin.Denom).Sub(coin)
		available := d.Shares.Sub(sdk.NewDecFromInt(other.Amount))
		// Reserve one share per surviving unit, including wallet dust.
		// Neither a historical deficit nor unrelated surplus belongs to Community.
		shares := sdkmath.LegacyMinDec(sdk.NewDecFromInt(coin.Amount), sdkmath.LegacyMaxDec(available, sdk.ZeroDec()))
		burns = append(burns, savingsBurn{coin, val, shares})
		if err := app.bankKeeper.SendCoinsFromModuleToModule(ctx, savings.ModuleName, liquid.ModuleName, coins); err != nil {
			return nil, fmt.Errorf("send residual to Liquid: %w", err)
		}
		if err := app.bankKeeper.BurnCoins(ctx, liquid.ModuleName, coins); err != nil {
			return nil, fmt.Errorf("burn residual: %w", err)
		}
		if !app.bankKeeper.GetSupply(ctx, coin.Denom).IsEqual(other) {
			return nil, fmt.Errorf("unexpected supply after burning %s", coin)
		}
	}
	app.savingsKeeper.DeleteDeposit(ctx, deposits[0])
	return burns, nil
}

// Restore the shares to Community first. The SDK then owns the full
// unbonding lifecycle, including holds, slashing and payment to Community.
func (app *App) unbondSavingsBacking(ctx sdk.Context, burn savingsBurn) error {
	pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
	sk := app.stakingKeeper
	val := burn.validator
	var id uint64
	amount := sdk.ZeroInt()
	completion := ""
	if burn.shares.IsPositive() {
		before, _ := sk.GetUnbondingDelegation(ctx, pool, val)
		if len(before.Entries) >= int(sk.MaxEntries(ctx)) {
			return staking.ErrMaxUnbondingDelegationEntries
		}
		// SDK AddEntry merges on both height and deadline. Each payment
		// needs a distinct entry and ID through slashing and maturity.
		deadline := ctx.BlockTime().Add(sk.UnbondingTime(ctx))
		for _, entry := range before.Entries {
			if entry.CreationHeight == ctx.BlockHeight() && entry.CompletionTime.Equal(deadline) {
				return fmt.Errorf("would merge Community unbonding for %s", val)
			}
		}
		if err := app.moveResidualShares(ctx, val, burn.shares); err != nil {
			return err
		}
		end, err := sk.Undelegate(ctx, pool, val, burn.shares)
		if err != nil {
			return fmt.Errorf("undelegate Community shares: %w", err)
		}
		// Removing the last delegation from an unbonded validator settles
		// its commission. Staking only logs an error from the removal hook.
		if _, found := sk.GetValidator(ctx, val); !found {
			store := ctx.KVStore(app.keys[dist.StoreKey])
			if store.Has(dist.GetValidatorOutstandingRewardsKey(val)) ||
				store.Has(dist.GetValidatorAccumulatedCommissionKey(val)) {
				return fmt.Errorf("unsettled rewards for removed validator %s", val)
			}
		}
		after, found := sk.GetUnbondingDelegation(ctx, pool, val)
		if !found || len(after.Entries) != len(before.Entries)+1 {
			return fmt.Errorf("expected a new Community unbonding for %s", val)
		}
		// The SDK may queue zero whole ukava. Only the unmatched module
		// balance takes this path. Wallet burns keep their existing guard.
		entry := after.Entries[len(before.Entries)]
		if entry.UnbondingId == 0 || entry.CreationHeight != ctx.BlockHeight() || !entry.CompletionTime.Equal(end) {
			return fmt.Errorf("unexpected Community unbonding for %s", val)
		}
		id, amount = entry.UnbondingId, entry.Balance
		completion = end.UTC().Format(time.RFC3339Nano)
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(savingsBKAVARetired,
		sdk.NewAttribute("validator", val.String()),
		sdk.NewAttribute("burned", burn.coin.String()),
		sdk.NewAttribute("shares", burn.shares.String()),
		sdk.NewAttribute("recipient", pool.String()),
		sdk.NewAttribute("pending_ukava", amount.String()),
		sdk.NewAttribute("unbonding_id", strconv.FormatUint(id, 10)),
		sdk.NewAttribute("completion_time", completion)))
	return nil
}

// Mirror Liquid's share transfer hooks for these two module accounts only.
// Unlike a wallet redemption, the shares can be fractional and can be worth
// less than one ukava. Neither account has vesting bookkeeping.
func (app *App) moveResidualShares(ctx sdk.Context, val sdk.ValAddress, shares sdk.Dec) error {
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleName)
	pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
	sk := app.stakingKeeper
	src, found := sk.GetDelegation(ctx, backer, val)
	if !found || shares.GT(src.Shares) || backer.Equals(val) || pool.Equals(val) || sk.BondDenom(ctx) != "ukava" {
		return fmt.Errorf("invalid Liquid source for %s", val)
	}
	// A prior source-validator infraction can slash unbonding entries
	// at the receiving validator. Keep both sides clear of that exposure.
	for _, addr := range []sdk.AccAddress{backer, pool} {
		if sk.HasReceivingRedelegation(ctx, addr, val) || !app.distrKeeper.GetDelegatorWithdrawAddr(ctx, addr).Equals(addr) {
			return fmt.Errorf("unexpected redelegation or reward recipient for %s", addr)
		}
	}
	hooks := sk.Hooks()
	if err := hooks.BeforeDelegationSharesModified(ctx, backer, val); err != nil {
		return fmt.Errorf("prepare Liquid delegation: %w", err)
	}
	src.Shares = src.Shares.Sub(shares)
	if src.Shares.IsZero() {
		if err := sk.RemoveDelegation(ctx, src); err != nil {
			return fmt.Errorf("remove Liquid delegation: %w", err)
		}
	} else {
		sk.SetDelegation(ctx, src)
		if err := hooks.AfterDelegationModified(ctx, backer, val); err != nil {
			return fmt.Errorf("update Liquid delegation: %w", err)
		}
	}

	dst, found := sk.GetDelegation(ctx, pool, val)
	if found {
		if err := hooks.BeforeDelegationSharesModified(ctx, pool, val); err != nil {
			return fmt.Errorf("prepare Community delegation: %w", err)
		}
	} else {
		if err := hooks.BeforeDelegationCreated(ctx, pool, val); err != nil {
			return fmt.Errorf("create Community delegation: %w", err)
		}
		dst = staking.NewDelegation(pool, val, sdk.ZeroDec())
	}
	dst.Shares = dst.Shares.Add(shares)
	sk.SetDelegation(ctx, dst)
	if err := hooks.AfterDelegationModified(ctx, pool, val); err != nil {
		return fmt.Errorf("update Community delegation: %w", err)
	}
	return nil
}
