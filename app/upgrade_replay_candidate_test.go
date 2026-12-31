//go:build upgrade_replay && rocksdb

package app

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/state"
	cmt "github.com/cometbft/cometbft/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/cosmos/cosmos-sdk/version"
	upgradetypes "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	committee "github.com/kava-labs/kava/x/committee/types"
	earn "github.com/kava-labs/kava/x/earn/types"
)

// TestUpgradeReplayCandidate runs U and U+1, then U+2 in a fresh process.
func TestUpgradeReplayCandidate(t *testing.T) {
	home, phase := os.Getenv("WD_HOME"), os.Getenv("WD_PHASE")
	require.Contains(t, []string{"resume", "restart"}, phase)
	fmt.Printf("phase=%s revision=%s go=%s\n", phase, version.Commit, runtime.Version())
	r := readReplay(t)
	var calls int
	var checkBacking func(sdk.Context)
	var wantSwap swapInventory
	var wantEarn earnInventory
	app := openReplayApp(t, home, func(app *App) {
		app.upgradeKeeper.SetUpgradeHandler(replayPlanName, func(
			ctx sdk.Context, _ upgradetypes.Plan, from module.VersionMap,
		) (module.VersionMap, error) {
			calls++
			opening := ctx.WithGasMeter(sdk.NewInfiniteGasMeter())
			require.Equal(t, wantSwap, mustReadSwapCustody(t, app, opening))
			require.Equal(t, wantEarn, mustReadEarnCustody(t, app, opening))
			checkCommittees := expectMemberCommittees(t, app, ctx)
			start := ctx.GasMeter().GasConsumed()
			versions, err := app.runV029Upgrade(ctx, from, replayRewardFunding())
			require.NoError(t, err)
			fmt.Printf("upgrade height=%d gas=%d\n", ctx.BlockHeight(), ctx.GasMeter().GasConsumed()-start)
			checkCommittees()
			checkBacking(opening)
			return versions, nil
		})
	})

	first, last, wantCalls := 2, 3, 1
	if phase == "restart" {
		first, last, wantCalls = 4, 4, 0
	}
	previous := replayInfo(t, app)
	require.Equal(t, r.Height+int64(first)-1, previous.LastBlockHeight)
	data, err := fs.ReadFile(os.DirFS(home), replayState)
	require.NoError(t, err)
	var s state.State
	require.NoError(t, cmtjson.Unmarshal(data, &s))
	require.Equal(t, r.Chain, s.ChainID)
	require.Equal(t, previous.LastBlockHeight, s.LastBlockHeight)
	require.Equal(t, previous.LastBlockAppHash, s.AppHash)

	plan := upgradetypes.Plan{Name: replayPlanName, Height: r.Height + 2}
	ctx := app.NewContext(true, *r.blocks[first-1].Block.Header.ToProto())
	stored := app.upgradeKeeper.GetModuleVersionMap(ctx)
	wantVersions := replayVersions(t, stored, app.mm.GetVersionMap())
	pending, found := app.upgradeKeeper.GetUpgradePlan(ctx)
	if phase == "resume" {
		require.True(t, found)
		require.Equal(t, plan, pending)
		require.Zero(t, app.upgradeKeeper.GetDoneHeight(ctx, plan.Name))
		saved, err := app.upgradeKeeper.ReadUpgradeInfoFromDisk()
		require.NoError(t, err)
		require.Equal(t, plan, saved)
	} else {
		require.False(t, found)
		require.Equal(t, plan.Height, app.upgradeKeeper.GetDoneHeight(ctx, plan.Name))
		require.Equal(t, wantVersions, stored)
	}

	// H+1 replays real transactions. Inventory H separately and compare the
	// empty upgrade blocks to the last committed state before the upgrade.
	if phase == "resume" {
		checkpoint, err := app.CreateQueryContext(r.Height, false)
		require.NoError(t, err)
		custody, err := readBKAVACustody(app, checkpoint)
		require.NoError(t, err)
		logBKAVACustody(r.Height, custody)
		logEarnCustody(r.Height, mustReadEarnCustody(t, app, checkpoint))
		logSwapCustody(r.Height, mustReadSwapCustody(t, app, checkpoint))
		replayBEP3(t, app, checkpoint.WithBlockHeader(*r.blocks[0].Block.Header.ToProto()).WithChainID(r.Chain), true)
	}
	before, err := app.CreateQueryContext(plan.Height-1, false)
	require.NoError(t, err)
	before = before.WithBlockHeader(*r.blocks[1].Block.Header.ToProto()).WithChainID(r.Chain)
	wantBEP3 := replayBEP3(t, app, before, true)
	wantEarn = mustReadEarnCustody(t, app, before)
	saved := expectedSavingsReturns(app, before, wantEarn)
	wantSwap = mustReadSwapCustody(t, app, before)
	returns := expectedSwapReturns(wantSwap)
	if phase == "resume" {
		logEarnCustody(plan.Height-1, wantEarn)
		logSwapCustody(plan.Height-1, wantSwap)
		logSwapAllocations(plan.Height-1, wantSwap)
	}
	wantCustody, err := readBKAVACustody(app, before)
	require.NoError(t, err)
	// Recreate the upgrade's time and height from U-1 on both process starts.
	// Account for residual transfers, burns and staking hooks separately from
	// the two sets of wallet credits, including any validator commission.
	ref, _ := before.WithBlockHeader(*r.blocks[2].Block.Header.ToProto()).CacheContext()
	wantCustody = wantCustody.afterSavings()
	retired := projectSavingsResiduals(t, app, ref, wantEarn.unmatched, wantCustody)
	steps := expectRepairedCustody(t, app, ref, wantCustody)
	ref = ref.WithEventManager(sdk.NewEventManager())
	checkBacking = projectBacking(t, app, ref, steps, retired)
	receipts := sdk.MarkEventsToIndex(ref.EventManager().Events().ToABCIEvents(), nil)
	// Old unbondings can credit a settlement wallet and update vesting
	// in EndBlock. Project these credits separately from both payouts,
	// including blocks preceding a restart.
	wallets, _ := ref.CacheContext()
	checkReturns := expectSettledReturns(t, app, before, wallets, returns, saved, wantBEP3, wantCustody)
	projectEnd := func(i int) map[string]sdk.Coins {
		wallets = wallets.WithBlockHeader(*r.blocks[i].Block.Header.ToProto())
		credits := projectMaturities(t, app, wallets, retired)
		if credits != nil {
			checkReturns = expectSettledReturns(t, app, before, wallets, returns, saved, wantBEP3, wantCustody)
		}
		return credits
	}
	checkState := func(ctx sdk.Context) {
		t.Helper()
		checkSwapSettlement(t, app, wallets, ctx, wantSwap, returns, saved)
		checkSavingsRecords(t, app, before, wallets, ctx, wantEarn)
		checkReturns(ctx)
		checkRetirements(t, app, ctx, ref, retired, false)
	}
	if phase == "restart" {
		for i := 2; i < first; i++ {
			projectEnd(i)
		}
		checkState(ctx)
	}
	for i := first; i <= last; i++ {
		block := r.nextBlock(t, i, s)
		// EndBlock updates at U first affect the active set at U+2. The
		// replay has no subsequent block to check votes against that set.
		if i == 4 {
			fmt.Printf("validator_set height=%d recorded=%X replay=%X power=%d\n",
				block.Height, []byte(r.blocks[i].Block.ValidatorsHash), s.Validators.Hash(), s.Validators.TotalVotingPower())
		}
		req := replayRequest(block, s.LastValidators)
		upgrading := req.Header.Height == plan.Height
		rewards := app.NewContext(true, req.Header)
		if upgrading {
			// The capped payout uses Community's balance after in-kind
			// transfers and hook rewards. Unbonding principal is still pending.
			rewards = ref
		}
		checkRewards := expectRewardBlock(t, app, rewards, projectEnd(i))
		begin := time.Now()
		result := app.BeginBlock(req)
		elapsed := time.Since(begin)
		fmt.Printf("begin_block height=%d bytes=%d duration_us=%d\n",
			req.Header.Height, result.Size(), elapsed.Microseconds())
		encoded, err := result.Marshal()
		require.NoError(t, err)
		fmt.Printf("begin_response height=%d sha256=%x\n", req.Header.Height, sha256.Sum256(encoded))
		events := result.Events
		swapStart, paid := returns.checkEvents(t, events, upgrading)
		savingsStart, credits, residualStart := saved.checkEvents(t, events, upgrading)
		if upgrading {
			if len(paid) > 0 && len(credits) > 0 {
				require.Equal(t, swapStart+len(paid), savingsStart, "Savings must immediately follow Swap")
			}
			if residualStart >= 0 && len(paid) > 0 {
				require.GreaterOrEqual(t, residualStart, swapStart+len(paid))
			}
			logSwapEvents(plan.Height, paid)
			logSavingsEvents(plan.Height, credits, saved, wantEarn)
		}
		require.Equal(t, wantCalls, calls)
		checkRepairEvents(t, app, req.Header.Height, receipts, events, upgrading)
		s.LastResultsHash = cmt.NewResults(nil).Hash()
		commitReplayBlock(t, app, home, block, &s)
		ctx = app.NewContext(true, req.Header)
		checkRewards(ctx, events)
		for _, com := range app.committeeKeeper.GetCommittees(ctx) {
			require.IsType(t, &committee.MemberCommittee{}, com)
		}
		checkState(ctx)
		if upgrading {
			// Quote the opening allocation using post-repair validator rates.
			q := quoteEarnBKAVA(t, app, before, ctx, wantEarn)
			fmt.Printf("quote earn height=%d positions=%d with_wallet=%d below_floor=%d below_allocation=%d sha256=%x\n",
				plan.Height, q.positions, q.withWallet, q.belowFloor, q.belowAllocation, q.digest)
		}
		fmt.Printf("bKAVA returns reconciled, backing covered height=%d\n", req.Header.Height)
		require.Equal(t, plan.Height, app.upgradeKeeper.GetDoneHeight(ctx, plan.Name))
		_, found = app.upgradeKeeper.GetUpgradePlan(ctx)
		require.False(t, found)
		require.Equal(t, wantVersions, app.upgradeKeeper.GetModuleVersionMap(ctx))
	}
	fmt.Printf("%s handler calls %d\n", phase, calls)
}

// Hash the ordered rows so an independent calculation can check every
// proposed return without logging individual accounts. Keep zero amounts.
func logSwapAllocations(height int64, inv swapInventory) {
	all := sha256.New()
	var positions, oneZero, bothZero int
	for _, id := range slices.Sorted(maps.Keys(inv.pools)) {
		rows := inv.pools[id].allocations
		pool := sha256.New()
		out := io.MultiWriter(pool, all)
		for _, row := range rows {
			fmt.Fprintf(out, "%s\t%x\t%s\t%s\t%s\t%s\t%s\n",
				row.PoolID, row.Owner.Bytes(), row.Shares,
				row.AmountA.Denom, row.AmountA.Amount, row.AmountB.Denom, row.AmountB.Amount)
			switch {
			case row.AmountA.IsZero() && row.AmountB.IsZero():
				bothZero++
			case row.AmountA.IsZero() || row.AmountB.IsZero():
				oneZero++
			}
		}
		positions += len(rows)
		fmt.Printf("Swap allocation height=%d pool=%s positions=%d hash=%x\n", height, id, len(rows), pool.Sum(nil))
	}
	fmt.Printf("Swap allocations height=%d positions=%d one_zero=%d both_zero=%d hash=%x\n",
		height, positions, oneZero, bothZero, all.Sum(nil))
}

func logSwapCustody(height int64, inv swapInventory) {
	var positions int
	for _, id := range slices.Sorted(maps.Keys(inv.pools)) {
		p := inv.pools[id]
		positions += len(p.positions)
		var oneZero, bothZero int
		for _, pos := range p.positions {
			switch len(pos.value) {
			case 0:
				bothZero++
			case 1:
				oneZero++
			}
		}
		fmt.Printf("Swap pool=%s reserves=%s shares=%s positions=%d floors=%q remainder=%q one_zero=%d both_zero=%d\n",
			id, p.Reserves(), p.TotalShares, len(p.positions), p.floored, p.Reserves().Sub(p.floored...), oneZero, bothZero)
	}
	for _, addr := range slices.Sorted(maps.Keys(inv.owners)) {
		owner := inv.owners[addr]
		if owner != (swapRecipient{}) {
			fmt.Printf("Swap recipient=%s module=%q blocked=%t missing=%t\n", addr, owner.module, owner.blocked, owner.missing)
		}
	}
	fmt.Printf("Swap custody height=%d pools=%d owners=%d positions=%d bank=%q\n",
		height, len(inv.pools), len(inv.owners), positions, inv.bank)
}

func logEarnCustody(height int64, inv earnInventory) {
	var modules []string
	var blocked, missing, vesting int
	for _, recipient := range inv.recipients {
		if recipient.module != "" {
			modules = append(modules, recipient.module)
		}
		if recipient.blocked {
			blocked++
		}
		if recipient.missing {
			missing++
		}
		if recipient.vesting {
			vesting++
		}
	}
	slices.Sort(modules)
	fmt.Printf("Earn custody height=%d denoms=%d direct=%q unmatched=%q earn_bank=%q hard_stored=%q "+
		"recipients=%d modules=%v blocked=%d missing=%d vesting=%d ownership=%X\n",
		height, len(inv.bank), inv.direct, inv.unmatched, inv.earnBank, inv.hardSupply,
		len(inv.recipients), modules, blocked, missing, vesting, inv.ownerDigest)
	for _, coin := range inv.hardSupply {
		if inv.vaults[coin.Denom] == nil {
			fmt.Printf("Earn HARD residual height=%d amount=%s\n", height, coin)
		}
	}
	for _, denom := range slices.Sorted(maps.Keys(inv.vaults)) {
		v := inv.vaults[denom]
		fmt.Printf("Earn vault height=%d denom=%s strategy=%s shares=%s owners=%d",
			height, denom, v.strategy, v.shares, v.owners)
		if v.strategy == earn.STRATEGY_TYPE_SAVINGS {
			assets := inv.saved.AmountOf(denom)
			fmt.Printf(" assets=%s floored=%s rounding=%s", assets, v.floored, assets.Sub(v.floored))
		}
		fmt.Println()
	}
	// Include every position in raw address order without printing accounts.
	for _, denom := range slices.Sorted(maps.Keys(inv.allocations)) {
		rows := inv.allocations[denom]
		assets := inv.saved.AmountOf(denom)
		digest := sha256.New()
		var zero int
		for _, row := range rows {
			fmt.Fprintf(digest, "%s %x %s %s\n", denom, row.Owner.Bytes(), row.Shares.Amount, row.Amount.Amount)
			if row.Amount.IsZero() {
				zero++
			}
		}
		fmt.Printf("allocation earn height=%d denom=%s owners=%d assets=%s extra=%s zero=%d sha256=%x\n",
			height, denom, len(rows), assets, assets.Sub(inv.vaults[denom].floored), zero, digest.Sum(nil))
	}
}

func logBKAVACustody(height int64, inv bkavaInventory) {
	var vaults, positions, unmatched, rounding, short int
	for _, denom := range slices.Sorted(maps.Keys(inv.byDenom)) {
		row := inv.byDenom[denom]
		if row.vaultShares.IsPositive() {
			vaults++
		}
		positions += row.owners
		missing, dust := row.residuals()
		if missing.IsPositive() {
			unmatched++
		}
		if dust.IsPositive() {
			rounding++
		}
		uncovered := row.uncovered()
		if uncovered.IsPositive() {
			short++
		}
		fmt.Printf("bKAVA denom=%s supply=%s delegated=%s savings=%s direct=%s earn=%s "+
			"shares=%s owners=%d floored=%s unmatched=%s rounding=%s uncovered=%s\n",
			denom, row.supply, row.delegated, row.bank, row.direct, row.earn,
			row.vaultShares, row.owners, row.floored, missing, dust, uncovered)
	}
	fmt.Printf("bKAVA custody height=%d denoms=%d vaults=%d owners=%d positions=%d unmatched=%d rounding=%d short=%d\n",
		height, len(inv.byDenom), vaults, inv.owners, positions, unmatched, rounding, short)
	if short > 0 {
		fmt.Printf("WARNING %d bKAVA denominations already lack enough Liquid shares for full redemption\n", short)
	}
}

// Reject accidental changes to the active module set before running migrations.
// The SDK updates version entries in place, preserving the retired bridge entry.
func replayVersions(t *testing.T, stored, active module.VersionMap) module.VersionMap {
	t.Helper()
	const bridge = "bridge"
	require.NotContains(t, active, bridge)
	want := maps.Clone(active)
	if v, ok := stored[bridge]; ok {
		require.Equal(t, uint64(1), v)
		want[bridge] = v
		fmt.Printf("historical module %s:%d\n", bridge, v)
	}
	for _, name := range slices.Sorted(maps.Keys(stored)) {
		require.Contains(t, want, name, "unexpected stored module %s", name)
	}
	var migrations uint64
	for _, name := range slices.Sorted(maps.Keys(active)) {
		from, ok := stored[name]
		require.True(t, ok, "missing stored version for %s", name)
		to := active[name]
		require.LessOrEqual(t, from, to, "downgrade of %s", name)
		if from < to {
			fmt.Printf("module migration %s %d -> %d\n", name, from, to)
			migrations += to - from
		}
	}
	fmt.Printf("module versions %v\nmodule migrations %d\n", active, migrations)
	return want
}

// Check the upgrade itself before Committee can process any surviving votes.
// Earlier module migrations also remove retired parameter permissions.
func expectMemberCommittees(t *testing.T, app *App, ctx sdk.Context) func() {
	t.Helper()
	k := app.committeeKeeper
	next, err := k.GetNextProposalID(ctx)
	require.NoError(t, err)
	var members []uint64
	for _, com := range k.GetCommittees(ctx) {
		if token, ok := com.(*committee.TokenCommittee); ok {
			count := len(k.GetProposalsByCommittee(ctx, token.ID))
			fmt.Printf("retiring committee id=%d denom=%s proposals=%d\n", token.ID, token.TallyDenom, count)
			continue
		}
		members = append(members, com.GetID())
	}
	proposals := slices.DeleteFunc(k.GetProposals(ctx), func(p committee.Proposal) bool {
		return !slices.Contains(members, p.CommitteeID)
	})
	votes := slices.DeleteFunc(k.GetVotes(ctx), func(v committee.Vote) bool {
		return !slices.ContainsFunc(proposals, func(p committee.Proposal) bool { return p.ID == v.ProposalID })
	})
	return func() {
		t.Helper()
		got := k.GetCommittees(ctx)
		require.Len(t, got, len(members))
		for i, com := range got {
			require.IsType(t, &committee.MemberCommittee{}, com)
			require.Equal(t, members[i], com.GetID())
		}
		id, err := k.GetNextProposalID(ctx)
		require.NoError(t, err)
		require.Equal(t, next, id)
		require.Equal(t, proposals, k.GetProposals(ctx))
		require.Equal(t, votes, k.GetVotes(ctx))
		fmt.Printf("member committees ids=%v next=%d proposals=%d votes=%d\n", members, id, len(proposals), len(votes))
	}
}
