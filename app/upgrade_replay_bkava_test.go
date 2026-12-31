//go:build upgrade_replay && rocksdb

package app

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"testing"

	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	dist "github.com/cosmos/cosmos-sdk/x/distribution/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	bep3 "github.com/kava-labs/kava/x/bep3/types"
	community "github.com/kava-labs/kava/x/community/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

// The first retained checkpoint includes 147 Distribution payments and
// 41,969 ukava of ordinary sends. Use the same verified rewards for later
// checkpoints. The release handler supplies its own reviewed figures.
func replayRewardFunding() liquidRewardFunding {
	return liquidRewardFunding{
		chainID: replayChainID, height: 23_979_544,
		balanceUKava: 183_067_757_775, rewardsUKava: 183_067_715_806,
	}
}

type bkavaOwner struct {
	balance sdk.Coin
	account auth.AccountI
}

// The Earn and Savings digest cannot detect transfers between wallets.
// Compare all bKAVA owners and their account records, including vesting.
func readBKAVAOwners(t *testing.T, app *App, ctx sdk.Context, inv bkavaInventory) []bkavaOwner {
	t.Helper()
	var owners []bkavaOwner
	for _, denom := range slices.Sorted(maps.Keys(inv.byDenom)) {
		total := sdkmath.ZeroInt()
		page := &query.PageRequest{Limit: 100}
		for {
			resp, err := app.bankKeeper.DenomOwners(sdk.WrapSDKContext(ctx), &bank.QueryDenomOwnersRequest{
				Denom: denom, Pagination: page,
			})
			require.NoError(t, err)
			for _, owner := range resp.DenomOwners {
				require.True(t, owner.Balance.IsPositive(), "stale holder for %s", denom)
				addr, err := sdk.AccAddressFromBech32(owner.Address)
				require.NoError(t, err)
				account := app.accountKeeper.GetAccount(ctx, addr)
				require.NotNil(t, account)
				owners = append(owners, bkavaOwner{owner.Balance, account})
				total = total.Add(owner.Balance.Amount)
			}
			page.Key = resp.Pagination.NextKey
			if len(page.Key) == 0 {
				break
			}
		}
		require.True(t, inv.byDenom[denom].supply.Equal(total), "holder total for %s", denom)
	}
	return owners
}

// Migrations can also change the permissions of existing module holders.
// Normalize only the expected records, preserving account identities and balances.
func projectHolderPermissions(app *App, owners []bkavaOwner) {
	for _, owner := range owners {
		if account, ok := owner.account.(*auth.ModuleAccount); ok {
			switch account.Name {
			case liquid.ModuleName, kavadist.KavaDistMacc, bep3.ModuleName:
				_, account.Permissions = app.accountKeeper.GetModuleAddressAndPermissions(account.Name)
			}
		}
	}
}

type expectedRepair struct {
	denom                 string
	pool                  string
	validator             staking.Validator
	cost                  sdkmath.Int
	before, issued, after sdk.Dec
}

// Find the first whole amount that actually issues enough shares. This is
// independent of the keeper's inverse calculation. Update only the expected
// backing, leaving the owner digest, custody and supply untouched.
func expectRepairedCustody(t *testing.T, app *App, before sdk.Context, want bkavaInventory) []expectedRepair {
	t.Helper()
	var steps []expectedRepair
	for _, denom := range slices.Sorted(maps.Keys(want.byDenom)) {
		row := want.byDenom[denom]
		if row.uncovered().IsZero() {
			continue
		}
		addr, err := liquid.ParseLiquidStakingTokenDenom(denom)
		require.NoError(t, err)
		v, found := app.stakingKeeper.GetValidator(before, addr)
		require.True(t, found)
		covers := func(n int) bool {
			issued, err := v.SharesFromTokens(sdk.NewInt(int64(n)))
			require.NoError(t, err)
			return row.delegated.Add(issued).GTE(sdk.NewDecFromInt(row.supply))
		}
		minimum := sort.Search(repairCapUKava+1, covers)
		require.LessOrEqual(t, minimum, repairCapUKava)
		require.Positive(t, minimum)
		require.False(t, covers(minimum-1))
		cost := sdk.NewInt(int64(minimum))
		validator, issued := v.AddTokensFromDel(cost)
		pool := staking.NotBondedPoolName
		if v.IsBonded() {
			pool = staking.BondedPoolName
		}
		after := row.delegated.Add(issued)
		steps = append(steps, expectedRepair{denom, pool, validator, cost, row.delegated, issued, after})
		row.delegated = after
	}
	return steps
}

// Project only the Bank and Distribution effects at U. The share and queue
// expectations come from the opening validator records, independently of the
// keeper's Delegate, Undelegate and upgrade paths.
func projectBacking(
	t *testing.T, app *App, ref sdk.Context, steps []expectedRepair, retired []expectedRetirement,
) func(sdk.Context) {
	t.Helper()
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleName)
	distr := app.distrKeeper
	balance := func(module string) sdkmath.Int {
		return app.bankKeeper.GetBalance(ref, app.accountKeeper.GetModuleAddress(module), "ukava").Amount
	}
	opening, distribution := balance(liquid.ModuleName), balance(dist.ModuleName)
	bonded, unbonded := balance(staking.BondedPoolName), balance(staking.NotBondedPoolName)
	pool := distr.GetFeePool(ref).CommunityPool.AmountOf("ukava")
	total := sdk.ZeroInt()
	coverage := make([]string, 0, len(steps))
	for _, step := range steps {
		total = total.Add(step.cost)
		coverage = append(coverage, step.project(t, app, ref, backer))
	}
	funding := replayRewardFunding()
	require.True(t, total.LTE(sdk.NewInt(repairCapUKava)) && total.LTE(sdk.NewInt(funding.rewardsUKava)))
	rewards := distribution.Sub(balance(dist.ModuleName))
	fractions := distr.GetFeePool(ref).CommunityPool.AmountOf("ukava").Sub(pool)
	closing := opening.Sub(total).Add(rewards)
	require.Equal(t, closing, balance(liquid.ModuleName))
	if len(steps) > 0 {
		ref.EventManager().EmitEvent(sdk.NewEvent(repairSummaryEvent,
			sdk.NewAttribute("validators", strconv.Itoa(len(steps))),
			sdk.NewAttribute("funding_height", strconv.FormatInt(funding.height, 10)),
			sdk.NewAttribute("verified_balance_ukava", strconv.FormatInt(funding.balanceUKava, 10)),
			sdk.NewAttribute("verified_rewards_ukava", strconv.FormatInt(funding.rewardsUKava, 10)),
			sdk.NewAttribute("opening_ukava", opening.String()),
			sdk.NewAttribute("principal_ukava", total.String()),
			sdk.NewAttribute("received_rewards_ukava", rewards.String()),
			sdk.NewAttribute("closing_ukava", closing.String()),
		))
	}

	// Freeze the repair figures before pricing the retirement hooks. Both
	// modules can receive rewards, and commission can go to a third party.
	bondedDelta := balance(staking.BondedPoolName).Sub(bonded)
	unbondedDelta := balance(staking.NotBondedPoolName).Sub(unbonded)
	require.Equal(t, total, bondedDelta.Add(unbondedDelta))
	communityBefore := balance(community.ModuleName)
	for _, r := range retired {
		r.project(t, app, ref)
	}
	return func(ctx sdk.Context) {
		t.Helper()
		for i, step := range steps {
			step.check(t, app, ctx, ref, backer)
			fmt.Print(coverage[i])
		}
		checkRetirements(t, app, ctx, ref, retired, true)
		for _, r := range retired {
			r.checkValidator(t, app, ctx, ref)
		}
		checkBackingBalances(t, app, ctx, ref)
		fmt.Printf("funding opening=%s spent=%s rewards=%s closing=%s fraction=%s bonded=%s not_bonded=%s\n",
			opening, total, rewards, closing, fractions, bondedDelta, unbondedDelta)
		fmt.Printf("retirement validators=%d liquid_ukava=%s community_ukava=%s bonded_release=%s\n",
			len(retired), balance(liquid.ModuleName).Sub(closing), balance(community.ModuleName).Sub(communityBefore),
			bonded.Add(bondedDelta).Sub(balance(staking.BondedPoolName)))
	}
}

func checkBackingBalances(t *testing.T, app *App, ctx, ref sdk.Context) {
	t.Helper()
	bank, distr := app.bankKeeper, app.distrKeeper
	for _, name := range []string{liquid.ModuleName, community.ModuleName, dist.ModuleName,
		staking.BondedPoolName, staking.NotBondedPoolName} {
		addr := app.accountKeeper.GetModuleAddress(name)
		require.Equal(t, bank.GetAllBalances(ref, addr), bank.GetAllBalances(ctx, addr), name)
	}
	require.Equal(t, distr.GetFeePool(ref), distr.GetFeePool(ctx))
	require.Equal(t, bank.GetSupply(ref, "ukava"), bank.GetSupply(ctx, "ukava"))
}

func (step expectedRepair) project(t *testing.T, app *App, ref sdk.Context, backer sdk.AccAddress) string {
	t.Helper()
	addr := step.validator.GetOperator()
	supply := app.bankKeeper.GetSupply(ref, step.denom).Amount
	excess := step.after.Sub(sdk.NewDecFromInt(supply))
	distr := app.distrKeeper
	poolBefore := distr.GetFeePool(ref).CommunityPool.AmountOf("ukava")
	reward, err := distr.WithdrawDelegationRewards(ref, backer, addr)
	require.NoError(t, err)
	fraction := distr.GetFeePool(ref).CommunityPool.AmountOf("ukava").Sub(poolBefore)
	pool := "not_bonded"
	if step.validator.IsBonded() {
		pool = "bonded"
	}
	coins := sdk.NewCoins(sdk.NewCoin("ukava", step.cost))
	require.NoError(t, app.bankKeeper.DelegateCoinsFromAccountToModule(ref, backer, step.pool, coins))
	ref.EventManager().EmitEvent(sdk.NewEvent(repairEvent,
		sdk.NewAttribute("validator", addr.String()),
		sdk.NewAttribute("denom", step.denom),
		sdk.NewAttribute("funder", backer.String()),
		sdk.NewAttribute("supply", supply.String()),
		sdk.NewAttribute("shares_before", step.before.String()),
		sdk.NewAttribute("principal_ukava", step.cost.String()),
		sdk.NewAttribute("pool", step.pool),
		sdk.NewAttribute("shares_issued", step.issued.String()),
		sdk.NewAttribute("shares_after", step.after.String()),
		sdk.NewAttribute("excess_shares", excess.String()),
	))
	return fmt.Sprintf("coverage denom=%s supply=%s before=%s cost=%s issued=%s after=%s "+
		"excess=%s reward=%s fraction=%s pool=%s\n",
		step.denom, supply, step.before, step.cost, step.issued, step.after, excess, reward.AmountOf("ukava"), fraction, pool)
}

func (step expectedRepair) check(t *testing.T, app *App, ctx, ref sdk.Context, backer sdk.AccAddress) {
	t.Helper()
	addr := step.validator.GetOperator()
	v, ok := app.stakingKeeper.GetValidator(ctx, addr)
	require.True(t, ok)
	require.Equal(t, step.validator, v)
	del, ok := app.stakingKeeper.GetDelegation(ctx, backer, addr)
	require.True(t, ok)
	require.Equal(t, step.after, del.Shares)
	d := app.distrKeeper
	require.Equal(t, d.GetValidatorOutstandingRewardsCoins(ref, addr), d.GetValidatorOutstandingRewardsCoins(ctx, addr))
	start := d.GetDelegatorStartingInfo(ctx, addr, backer)
	require.EqualValues(t, ctx.BlockHeight(), start.Height)
	require.Equal(t, v.TokensFromSharesTruncated(del.Shares), start.Stake)
	require.Equal(t, d.GetValidatorCurrentRewards(ctx, addr).Period-1, start.PreviousPeriod)
}

// Check the complete, indexed Bank and hook sequence on the original
// BeginBlock response. A reward withdrawal can be preceded by a Bank send.
// Locate the first receipt, then compare the surrounding events in place.
func checkRepairEvents(t *testing.T, app *App, height int64, want, events []abci.Event, upgrading bool) {
	t.Helper()
	if !upgrading {
		want = nil
	}
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleName).String()
	pool := app.accountKeeper.GetModuleAddress(community.ModuleName).String()
	sender := app.accountKeeper.GetModuleAddress(savings.ModuleName).String()
	receipt := func(e abci.Event) bool {
		switch e.Type {
		case repairEvent, repairSummaryEvent, savingsBKAVARetired:
			return true
		case dist.EventTypeWithdrawRewards:
			a, ok := sdk.Event(e).GetAttribute(dist.AttributeKeyDelegator)
			return ok && (a.Value == backer || a.Value == pool)
		}
		return false
	}
	first := slices.IndexFunc(events, receipt)
	if len(want) == 0 {
		require.Equal(t, -1, first)
	} else {
		offset := slices.IndexFunc(want, receipt)
		require.GreaterOrEqual(t, offset, 0)
		require.GreaterOrEqual(t, first, offset)
		start := first - offset
		end := start + len(want)
		require.LessOrEqual(t, end, len(events))
		for i, e := range want {
			require.Equal(t, e, events[start+i], "backing event %d", i)
		}
		require.False(t, slices.ContainsFunc(events[end:], receipt))
		for _, e := range events[start:] {
			switch e.Type {
			case savingsResidualTransferred:
				t.Fatal("residual after repair or retirement")
			case bank.EventTypeCoinSpent:
				a, _ := sdk.Event(e).GetAttribute(bank.AttributeKeySpender)
				require.NotEqual(t, sender, a.Value, "Savings payment after repair or retirement")
			case bank.EventTypeCoinBurn:
				a, _ := sdk.Event(e).GetAttribute(bank.AttributeKeyBurner)
				require.NotEqual(t, backer, a.Value, "burn after repair or retirement")
			}
		}
	}
	repairs := 0
	for _, e := range events {
		if e.Type == repairEvent {
			repairs++
		}
	}
	raw, err := json.Marshal(events)
	require.NoError(t, err)
	fmt.Printf("block_events height=%d count=%d repairs=%d hash=%x\n", height, len(events), repairs, sha256.Sum256(raw))
}
