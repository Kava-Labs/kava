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

	liquid "github.com/kava-labs/kava/x/liquid/types"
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
		require.Equal(t, inv.byDenom[denom].supply, total)
	}
	return owners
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

// Price reward withdrawals at U before U's ordinary Distribution BeginBlock.
// Use a discarded copy so the reference makes no changes to the replay.
func checkRepairAccounting(t *testing.T, app *App, ctx sdk.Context, steps []expectedRepair) func() []abci.Event {
	t.Helper()
	address := app.accountKeeper.GetModuleAddress
	backer := address(liquid.ModuleAccountName)
	bank, distr := app.bankKeeper, app.distrKeeper
	balance := func(module string) sdkmath.Int {
		return bank.GetBalance(ctx, address(module), "ukava").Amount
	}
	opening, distribution := balance(liquid.ModuleName), balance(dist.ModuleName)
	bonded, unbonded := balance(staking.BondedPoolName), balance(staking.NotBondedPoolName)
	supply := bank.GetSupply(ctx, "ukava")
	pool := distr.GetFeePool(ctx).CommunityPool.AmountOf("ukava")
	ref, _ := ctx.CacheContext()
	var receipts []abci.Event
	total := sdk.ZeroInt()
	for _, step := range steps {
		total = total.Add(step.cost)
		receipts = append(receipts, step.expectedEvents(t, app, ref, backer)...)
	}
	funding := replayRewardFunding()
	require.True(t, total.LTE(sdk.NewInt(repairCapUKava)) && total.LTE(sdk.NewInt(funding.rewardsUKava)))
	rewards := bank.GetBalance(ref, backer, "ukava").Amount.Sub(opening)
	fractions := distr.GetFeePool(ref).CommunityPool.AmountOf("ukava").Sub(pool)
	closing := opening.Sub(total).Add(rewards)
	if len(steps) > 0 {
		receipts = append(receipts, abci.Event(sdk.NewEvent(repairSummaryEvent,
			sdk.NewAttribute("validators", strconv.Itoa(len(steps))),
			sdk.NewAttribute("funding_height", strconv.FormatInt(funding.height, 10)),
			sdk.NewAttribute("verified_balance_ukava", strconv.FormatInt(funding.balanceUKava, 10)),
			sdk.NewAttribute("verified_rewards_ukava", strconv.FormatInt(funding.rewardsUKava, 10)),
			sdk.NewAttribute("opening_ukava", opening.String()),
			sdk.NewAttribute("principal_ukava", total.String()),
			sdk.NewAttribute("received_rewards_ukava", rewards.String()),
			sdk.NewAttribute("closing_ukava", closing.String()),
		)))
	}

	return func() []abci.Event {
		t.Helper()
		bondedDelta := balance(staking.BondedPoolName).Sub(bonded)
		unbondedDelta := balance(staking.NotBondedPoolName).Sub(unbonded)
		wantBonded := sdk.ZeroInt()
		for _, step := range steps {
			if step.validator.IsBonded() {
				wantBonded = wantBonded.Add(step.cost)
			}
			step.check(t, app, ctx, ref, backer)
		}
		require.Equal(t, wantBonded, bondedDelta)
		require.Equal(t, total.Sub(wantBonded), unbondedDelta)
		require.Equal(t, closing, balance(liquid.ModuleName))
		require.Equal(t, distribution.Sub(rewards), balance(dist.ModuleName))
		require.Equal(t, distr.GetFeePool(ref), distr.GetFeePool(ctx))
		require.Equal(t, supply, bank.GetSupply(ctx, "ukava"))
		fmt.Printf("funding opening=%s spent=%s rewards=%s closing=%s fraction=%s bonded=%s not_bonded=%s\n",
			opening, total, rewards, closing, fractions, bondedDelta, unbondedDelta)
		if len(receipts) == 0 {
			return nil
		}
		return sdk.MarkEventsToIndex(receipts, nil)
	}
}

func (step expectedRepair) expectedEvents(t *testing.T, app *App, ref sdk.Context, backer sdk.AccAddress) []abci.Event {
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
	fmt.Printf("coverage denom=%s supply=%s before=%s cost=%s issued=%s after=%s "+
		"excess=%s reward=%s fraction=%s pool=%s\n",
		step.denom, supply, step.before, step.cost, step.issued, step.after, excess, reward.AmountOf("ukava"), fraction, pool)
	return []abci.Event{
		abci.Event(sdk.NewEvent(dist.EventTypeWithdrawRewards,
			sdk.NewAttribute(sdk.AttributeKeyAmount, reward.String()),
			sdk.NewAttribute(dist.AttributeKeyValidator, addr.String()),
			sdk.NewAttribute(dist.AttributeKeyDelegator, backer.String()),
		)),
		abci.Event(sdk.NewEvent(repairEvent,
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
		)),
	}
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

func checkRepairEvents(t *testing.T, app *App, height int64, want, events []abci.Event) {
	t.Helper()
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName).String()
	got := make([]abci.Event, 0, len(want))
	repairs := 0
	for _, e := range events {
		switch e.Type {
		case repairEvent:
			repairs++
		case repairSummaryEvent:
		case dist.EventTypeWithdrawRewards:
			delegator, found := sdk.Event(e).GetAttribute(dist.AttributeKeyDelegator)
			if !found || delegator.Value != backer {
				continue
			}
		default:
			continue
		}
		got = append(got, e)
	}
	require.Len(t, got, len(want))
	for i := range want {
		require.Equal(t, want[i], got[i])
	}
	raw, err := json.Marshal(events)
	require.NoError(t, err)
	fmt.Printf("block_events height=%d count=%d repairs=%d hash=%x\n", height, len(events), repairs, sha256.Sum256(raw))
}
