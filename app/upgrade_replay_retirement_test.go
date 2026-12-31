//go:build upgrade_replay && rocksdb

package app

import (
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	dist "github.com/cosmos/cosmos-sdk/x/distribution/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	community "github.com/kava-labs/kava/x/community/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

type expectedRetirement struct {
	coin      sdk.Coin
	validator staking.Validator
	shares    sdk.Dec
	entry     staking.UnbondingDelegationEntry
}

// Price each release from the original delegation. The surviving supply
// includes direct returns, wallet balances and amounts below one whole ukava.
// A historical deficit can consume all the shares the burn would free.
func projectSavingsResiduals(
	t *testing.T, app *App, ref sdk.Context, unmatched sdk.Coins, custody bkavaInventory,
) []expectedRetirement {
	t.Helper()
	var retired []expectedRetirement
	sk, bank := app.stakingKeeper, app.bankKeeper
	for _, coin := range unmatched {
		coins := sdk.NewCoins(coin)
		if !isBKAVADenom(coin.Denom) {
			require.NoError(t, bank.SendCoinsFromModuleToModule(ref, savings.ModuleName, community.ModuleName, coins))
			continue
		}
		addr, err := liquid.ParseLiquidStakingTokenDenom(coin.Denom)
		require.NoError(t, err)
		v, found := sk.GetValidator(ref, addr)
		require.True(t, found)
		row := custody.byDenom[coin.Denom]
		require.NotNil(t, row)
		require.Equal(t, coin.Amount, row.earn)
		require.NoError(t, bank.SendCoinsFromModuleToModule(ref, savings.ModuleName, liquid.ModuleName, coins))
		require.NoError(t, bank.BurnCoins(ref, liquid.ModuleName, coins))
		row.earn, row.bank = sdk.ZeroInt(), sdk.ZeroInt()
		surviving := bank.GetSupply(ref, coin.Denom).Amount
		require.True(t, surviving.Equal(row.supply.Sub(coin.Amount)))
		row.supply = surviving
		// Keep unrelated excess delegation as well as all surviving backing.
		keep := row.delegated.Sub(sdk.NewDecFromInt(coin.Amount))
		if reserve := sdk.NewDecFromInt(row.supply); keep.LT(reserve) {
			keep = reserve
		}
		r := expectedRetirement{coin: coin, validator: v, shares: sdk.ZeroDec()}
		if row.delegated.GT(keep) {
			r.shares = row.delegated.Sub(keep)
			row.delegated = keep
			if keep.IsZero() {
				// The SDK deletes an empty delegation. Match the inventory's
				// canonical zero, independent of big.Int's backing slice.
				row.delegated = sdk.ZeroDec()
			}
			_, payout := v.RemoveDelShares(r.shares)
			end := ref.BlockTime().Add(sk.UnbondingTime(ref)).UTC()
			r.entry = staking.NewUnbondingDelegationEntry(ref.BlockHeight(), end, payout, sk.IncrementUnbondingID(ref))
		}
		retired = append(retired, r)
	}
	return retired
}

// Price both delegators' hooks independently of the share transfer. The
// immediate undelegation earns nothing in its creation block. Removing the
// last delegation on an unbonded validator also pays its final commission.
func (r expectedRetirement) project(t *testing.T, app *App, ref sdk.Context) {
	t.Helper()
	addr := r.validator.GetOperator()
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleName)
	pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
	pending, end := sdk.ZeroInt(), ""
	if r.shares.IsPositive() {
		d := app.distrKeeper
		_, err := d.WithdrawDelegationRewards(ref, backer, addr)
		require.NoError(t, err)
		if _, found := app.stakingKeeper.GetDelegation(ref, pool, addr); found {
			_, err := d.WithdrawDelegationRewards(ref, pool, addr)
			require.NoError(t, err)
		}
		denom, err := sdk.GetBaseDenom()
		if err != nil {
			denom = sdk.DefaultBondDenom
		}
		ref.EventManager().EmitEvent(sdk.NewEvent(dist.EventTypeWithdrawRewards,
			sdk.NewAttribute(sdk.AttributeKeyAmount, sdk.NewCoin(denom, sdk.ZeroInt()).String()),
			sdk.NewAttribute(dist.AttributeKeyValidator, addr.String()),
			sdk.NewAttribute(dist.AttributeKeyDelegator, pool.String()),
		))
		if r.validator.IsUnbonded() && r.shares.Equal(r.validator.DelegatorShares) {
			require.NoError(t, d.Hooks().AfterValidatorRemoved(ref, nil, addr))
		}
		pending = r.entry.Balance
		end = r.entry.CompletionTime.Format(time.RFC3339Nano)
		if r.validator.IsBonded() {
			coins := sdk.NewCoins(sdk.NewCoin("ukava", pending))
			require.NoError(t, app.bankKeeper.SendCoinsFromModuleToModule(
				ref, staking.BondedPoolName, staking.NotBondedPoolName, coins))
		}
	}
	ref.EventManager().EmitEvent(sdk.NewEvent(savingsBKAVARetired,
		sdk.NewAttribute("validator", addr.String()),
		sdk.NewAttribute("burned", r.coin.String()),
		sdk.NewAttribute("shares", r.shares.String()),
		sdk.NewAttribute("recipient", pool.String()),
		sdk.NewAttribute("pending_ukava", pending.String()),
		sdk.NewAttribute("unbonding_id", strconv.FormatUint(r.entry.UnbondingId, 10)),
		sdk.NewAttribute("completion_time", end),
	))
}

// Check the release at the handler boundary before ordinary EndBlock can
// change validator status or complete an earlier entry.
func (r expectedRetirement) checkValidator(t *testing.T, app *App, ctx, ref sdk.Context) {
	t.Helper()
	if r.shares.IsZero() {
		return // any deficit on the surviving supply is checked by the repair
	}
	addr := r.validator.GetOperator()
	for _, name := range []string{liquid.ModuleName, community.ModuleName} {
		del := app.accountKeeper.GetModuleAddress(name)
		d, found := app.stakingKeeper.GetDelegation(ctx, del, addr)
		require.Equal(t, found, app.distrKeeper.HasDelegatorStartingInfo(ctx, addr, del))
		if found {
			// Staking updates both reward starts before removing the
			// validator shares, so use the original exchange rate here.
			start := app.distrKeeper.GetDelegatorStartingInfo(ctx, addr, del)
			require.EqualValues(t, ctx.BlockHeight(), start.Height)
			require.Equal(t, r.validator.TokensFromSharesTruncated(d.Shares), start.Stake)
		}
	}
	v, found := app.stakingKeeper.GetValidator(ctx, addr)
	expected, _ := r.validator.RemoveDelShares(r.shares)
	if expected.IsUnbonded() && expected.DelegatorShares.IsZero() {
		require.False(t, found)
		store := ctx.KVStore(app.keys[dist.StoreKey])
		require.False(t, store.Has(dist.GetValidatorOutstandingRewardsKey(addr)))
		require.False(t, store.Has(dist.GetValidatorAccumulatedCommissionKey(addr)))
		return
	}
	require.True(t, found)
	require.Equal(t, expected, v)
	d := app.distrKeeper
	require.Equal(t, d.GetValidatorOutstandingRewardsCoins(ref, addr), d.GetValidatorOutstandingRewardsCoins(ctx, addr))
}

// Retain the old Community delegation and all prior entries. Check the
// distinct new entry by both ID and deadline, including zero-value entries.
func checkRetirements(t *testing.T, app *App, ctx, ref sdk.Context, retired []expectedRetirement, inHandler bool) {
	t.Helper()
	sk := app.stakingKeeper
	pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
	due := ref.BlockTime().Add(sk.UnbondingTime(ref))
	queue := sk.GetUBDQueueTimeSlice(ref, due)
	if inHandler {
		key := app.keys[staking.StoreKey]
		require.Equal(t, ref.KVStore(key).Get(staking.UnbondingIDKey), ctx.KVStore(key).Get(staking.UnbondingIDKey))
	}
	var ids []uint64
	total, zero := sdk.ZeroInt(), 0
	for _, r := range retired {
		addr := r.validator.GetOperator()
		r.checkCommunity(t, app, ctx, ref, inHandler)
		if r.shares.IsPositive() {
			e := r.entry
			require.Positive(t, e.UnbondingId)
			ids = append(ids, e.UnbondingId)
			total = total.Add(e.Balance)
			if e.Balance.IsZero() {
				zero++
			}
			queue = append(queue, staking.DVPair{DelegatorAddress: pool.String(), ValidatorAddress: addr.String()})
		}
	}
	require.Equal(t, queue, sk.GetUBDQueueTimeSlice(ctx, due))
	fmt.Printf("Community height=%d queued=%d zero=%d pending=%s ids=%v\n", ctx.BlockHeight(), len(ids), zero, total, ids)
}

func (r expectedRetirement) checkCommunity(t *testing.T, app *App, ctx, ref sdk.Context, inHandler bool) {
	t.Helper()
	sk := app.stakingKeeper
	pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
	addr := r.validator.GetOperator()
	prior, existed := sk.GetDelegation(ref, pool, addr)
	current, found := sk.GetDelegation(ctx, pool, addr)
	require.Equal(t, existed, found)
	require.Equal(t, prior, current)
	prev, _ := sk.GetUnbondingDelegation(ref, pool, addr)
	want := prev.Entries
	if !inHandler {
		want = slices.DeleteFunc(want, func(e staking.UnbondingDelegationEntry) bool {
			return e.IsMature(ctx.BlockTime()) && !e.OnHold()
		})
	}
	for _, old := range want {
		key := staking.GetUnbondingIndexKey(old.UnbondingId)
		store := app.keys[staking.StoreKey]
		require.Equal(t, ref.KVStore(store).Get(key), ctx.KVStore(store).Get(key))
	}
	if r.shares.IsPositive() {
		want = append(want, r.entry)
	}
	actual, found := sk.GetUnbondingDelegation(ctx, pool, addr)
	require.Equal(t, len(want) > 0, found)
	if !found {
		return
	}
	require.Len(t, actual.Entries, len(want))
	for i := range want {
		require.True(t, want[i].Equal(actual.Entries[i]), "%s entry %d: expected %v, got %v",
			r.coin.Denom, i, want[i], actual.Entries[i])
	}
	if r.shares.IsPositive() {
		indexed, ok := sk.GetUnbondingDelegationByUnbondingID(ctx, r.entry.UnbondingId)
		require.True(t, ok)
		require.Equal(t, actual, indexed)
		kind, ok := sk.GetUnbondingType(ctx, r.entry.UnbondingId)
		require.True(t, ok)
		require.Equal(t, staking.UnbondingType_UnbondingDelegation, kind)
	}
}

// Project EndBlock credits separately. Only consume the prior commit's
// queue in this discarded reference. Return nil when nothing matured.
func projectMaturities(
	t *testing.T, app *App, ctx sdk.Context, retired []expectedRetirement,
) map[string]sdk.Coins {
	t.Helper()
	sk := app.stakingKeeper
	balance := func(name string) sdk.Coins {
		return app.bankKeeper.GetAllBalances(ctx, app.accountKeeper.GetModuleAddress(name))
	}
	credits := make(map[string]sdk.Coins)
	for _, name := range []string{community.ModuleName, kavadist.KavaDistMacc, kavadist.FundModuleAccount} {
		credits[name] = balance(name)
	}
	changed := false
	for _, r := range retired {
		// A validator still unbonding at U pays its final commission
		// when the validator matures, not when its last shares exit.
		v := r.validator
		if v.IsUnbonding() && r.shares.Equal(v.DelegatorShares) && v.UnbondingOnHoldRefCount == 0 &&
			v.UnbondingHeight <= ctx.BlockHeight() && !v.UnbondingTime.After(ctx.BlockTime()) &&
			ctx.KVStore(app.keys[dist.StoreKey]).Has(dist.GetValidatorOutstandingRewardsKey(v.GetOperator())) {
			require.NoError(t, app.distrKeeper.Hooks().AfterValidatorRemoved(ctx, nil, v.GetOperator()))
			changed = true
		}
	}
	// More than one due timeslice can point to the same delegation.
	due := sk.DequeueAllMatureUBDQueue(ctx, ctx.BlockTime())
	for _, pair := range due {
		val, err := sdk.ValAddressFromBech32(pair.ValidatorAddress)
		require.NoError(t, err)
		addr := sdk.MustAccAddressFromBech32(pair.DelegatorAddress)
		if _, ok := sk.GetUnbondingDelegation(ctx, addr, val); ok {
			_, err = sk.CompleteUnbonding(ctx, addr, val)
			require.NoError(t, err)
		}
	}
	if !changed && len(due) == 0 {
		return nil
	}
	for name, before := range credits {
		credits[name] = balance(name).Sub(before...)
	}
	return credits
}
