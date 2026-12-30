package app

import (
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	legacygov "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	committee "github.com/kava-labs/kava/x/committee/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	v1 "github.com/kava-labs/kava/x/swap/legacy/v1"
	"github.com/kava-labs/kava/x/swap/settlement"
	"github.com/kava-labs/kava/x/swap/testutil"
	swap "github.com/kava-labs/kava/x/swap/types"
)

const swapVoteDenom = "swp"

func requireSwapRetired(t *testing.T, app *App, ctx sdk.Context) {
	t.Helper()
	requireRetiredSubspace(t, app, ctx, swap.ModuleName)
	requireNoKeys(t, app, ctx, swap.StoreKey, nil)
	addr, perms := app.accountKeeper.GetModuleAddressAndPermissions(swap.ModuleName)
	require.Equal(t, auth.NewModuleAddress(swap.ModuleName), addr)
	require.Empty(t, perms)
	acc := app.accountKeeper.GetAccount(ctx, addr).(*auth.ModuleAccount)
	require.NoError(t, acc.Validate())
	require.Empty(t, acc.Permissions)
	require.True(t, app.bankKeeper.BlockedAddr(addr))
	require.Empty(t, app.bankKeeper.GetAllBalances(ctx, addr))
}

// Fresh genesis credits the old reserves to the only LP. Recreate v1 in
// the test database so the same assets must reach that account via the upgrade.
func restoreSwapPools(t *testing.T, app *App, ctx sdk.Context, owner sdk.AccAddress) sdk.Coins {
	t.Helper()
	records := testutil.Records{Key: app.keys[swap.StoreKey], Codec: app.appCodec}
	var reserves sdk.Coins
	for _, row := range []struct {
		denom                string
		amount, usdx, shares int64
	}{
		{"btcb", 200_000_000, 100_000_000_000, 4_472_135_954},
		{"hard", 1_000_000_000, 1_000_000_000, 1_000_000_000},
		{swapVoteDenom, 5_000_000_000, 1_000_000_000, 2_236_067_977},
		{"ukava", 5_000_000_000, 1_000_000_000, 2_236_067_977},
	} {
		coins := sdk.NewCoins(sdk.NewInt64Coin(row.denom, row.amount), usdx(row.usdx))
		pool := v1.NewPoolRecord(coins, sdk.NewInt(row.shares))
		records.SetPool(ctx, pool)
		records.SetShare(ctx, v1.NewShareRecord(owner, pool.PoolID, pool.TotalShares))
		reserves = reserves.Add(coins...)
	}
	require.Equal(t, reserves, app.bankKeeper.GetAllBalances(ctx, owner))
	require.NoError(t, app.bankKeeper.SendCoinsFromAccountToModule(ctx, owner, swap.ModuleName, reserves))
	// Pool ownership comes from the records, even if governance has since
	// removed the pairs from the list of allowed pools.
	store := ctx.KVStore(app.keys[params.StoreKey])
	store.Set([]byte("swap/AllowedPools"), []byte(`[]`))
	store.Set([]byte("swap/SwapFee"), []byte(`"0.001500000000000000"`))
	return reserves
}

func TestV029SwapSettlement(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	run := newProtocolAppRunner(t, genesis.ChainID, MakeEncodingConfig())
	var header tmproto.Header
	var votes []abci.VoteInfo
	var owner sdk.AccAddress
	var account auth.AccountI
	var want sdk.Coins
	var plan upgrade.Plan
	checkClosed := func(app *App, ctx sdk.Context) {
		t.Helper()
		require.Equal(t, plan.Height, app.upgradeKeeper.GetDoneHeight(ctx, plan.Name))
		requireSwapRetired(t, app, ctx)
		require.Equal(t, uint64(2), app.upgradeKeeper.GetModuleVersionMap(ctx)[swap.ModuleName])
		require.Equal(t, account, app.accountKeeper.GetAccount(ctx, owner))
		require.Equal(t, want, app.bankKeeper.GetAllBalances(ctx, owner))
		require.Empty(t, app.committeeKeeper.GetVotes(ctx))
	}

	run(func(app *App) {
		header, votes = initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		requireSwapRetired(t, app, ctx)
		var err error
		owner, err = sdk.AccAddressFromBech32("kava173w2zz287s36ewnnkf4mjansnthnnsz7rtrxqc")
		require.NoError(t, err)
		want = restoreSwapPools(t, app, ctx, owner)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[swap.ModuleName], versions[committee.ModuleName] = 1, 5
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		account = app.accountKeeper.GetAccount(ctx, owner)
		require.IsType(t, &auth.BaseAccount{}, account)
		require.Empty(t, app.bankKeeper.GetAllBalances(ctx, owner))
		opening := mustReadSwapCustody(t, app, ctx)
		require.Len(t, opening.owners, 1)
		require.Len(t, opening.pools, 4)
		require.Equal(t, want, opening.bank)
		require.Len(t, want, 5)
		require.True(t, want.AmountOf(swapVoteDenom).IsPositive())

		// Neither a missing version nor an already retired version may skip
		// outstanding positions. The migration alone must never erase them.
		for _, tc := range []struct {
			module  string
			version uint64
			want    string
		}{
			{committee.ModuleName, 0, "unexpected Committee consensus version 0"},
			{committee.ModuleName, 8, "unexpected Committee consensus version 8"},
			{swap.ModuleName, 0, "unexpected Swap consensus version 0"},
			{swap.ModuleName, 3, "unexpected Swap consensus version 3"},
			{swap.ModuleName, 2, "unsettled Swap balance"},
		} {
			wrong := maps.Clone(versions)
			if tc.version == 0 {
				delete(wrong, tc.module)
			} else {
				wrong[tc.module] = tc.version
			}
			trial, _ := ctx.CacheContext()
			_, err = app.runV029Upgrade(trial, wrong, liquidRewardFunding{})
			require.ErrorContains(t, err, tc.want)
			require.Empty(t, trial.EventManager().Events())
			require.Equal(t, opening, mustReadSwapCustody(t, app, trial))
		}
		early, _ := ctx.CacheContext()
		_, err = app.mm.RunMigrations(early, app.configurator, versions)
		require.ErrorContains(t, err, "unsettled Swap balance")
		require.Equal(t, opening, mustReadSwapCustody(t, app, early))

		// Reproduce the old fixture without the LP account on a discarded copy.
		trial, _ := ctx.CacheContext()
		app.accountKeeper.RemoveAccount(trial, account)
		missing := mustReadSwapCustody(t, app, trial)
		_, err = app.runV029Upgrade(trial, versions, liquidRewardFunding{})
		require.ErrorContains(t, err, "missing owner")
		require.Empty(t, trial.EventManager().Events())
		require.Equal(t, missing, mustReadSwapCustody(t, app, trial))

		k := app.committeeKeeper
		base := *k.GetCommittees(ctx)[0].(*committee.MemberCommittee).BaseCommittee
		base.ID, base.TallyOption = 40, committee.TALLY_OPTION_DEADLINE
		token := &committee.TokenCommittee{
			BaseCommittee: &base, Quorum: sdk.MustNewDecFromStr("0.5"), TallyDenom: swapVoteDenom,
		}
		k.SetCommittee(ctx, token)
		proposal := legacygov.NewTextProposal("Open", "Retire before returning SWP")
		id, err := k.StoreNewProposal(ctx, proposal, token.ID, ctx.BlockTime().Add(time.Hour))
		require.NoError(t, err)
		k.SetVote(ctx, committee.NewVote(id, owner, committee.VOTE_TYPE_YES))
		// Only the existing holder's vote counts before the LP receives SWP.
		holder, err := sdk.AccAddressFromBech32("kava1qffzssyckxgrd7qm6g59r7rfjpp047kzaefatc")
		require.NoError(t, err)
		weight := app.bankKeeper.GetBalance(ctx, holder, token.TallyDenom).Amount
		require.True(t, weight.IsPositive())
		k.SetVote(ctx, committee.NewVote(id, holder, committee.VOTE_TYPE_NO))
		plan = upgrade.Plan{Name: t.Name(), Height: header.Height + 1}

		// A failure after the last payout must also undo the first tally.
		retry, _ := ctx.CacheContext()
		app.accountKeeper.RemoveAccount(retry, app.accountKeeper.GetModuleAccount(retry, kavadist.KavaDistMacc))
		bad := maps.Clone(versions)
		bad[kavadist.ModuleName] = 1
		_, err = app.runV029Upgrade(retry, bad, liquidRewardFunding{})
		require.ErrorContains(t, err, "missing or invalid kavadist module account")
		_, found := k.GetVote(retry, id, owner)
		require.True(t, found)
		require.Equal(t, opening, mustReadSwapCustody(t, app, retry))
		require.Empty(t, app.bankKeeper.GetAllBalances(retry, owner))
		require.Empty(t, retry.EventManager().Events())
		require.True(t, retry.KVStore(app.keys[params.StoreKey]).Has([]byte("swap/AllowedPools")))

		calls := registerRehearsalUpgrade(app, plan.Name)
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		header.Height++
		header.Time = header.Time.Add(6 * time.Second)
		result := app.BeginBlock(abci.RequestBeginBlock{Header: header, LastCommitInfo: abci.CommitInfo{Votes: votes}})
		var closed, paid, pools int
		for _, ev := range result.Events {
			switch ev.Type {
			case committee.EventTypeProposalClose:
				closed++
				attr, ok := sdk.Event(ev).GetAttribute(committee.AttributeKeyProposalTally)
				require.True(t, ok)
				var tally committee.QueryTallyResponse
				require.NoError(t, app.appCodec.UnmarshalJSON([]byte(attr.Value), &tally))
				require.Equal(t, id, tally.ProposalID)
				require.Equal(t, sdk.ZeroDec(), tally.YesVotes)
				require.Equal(t, sdk.NewDecFromInt(weight), tally.NoVotes)
				require.Equal(t, tally.NoVotes, tally.CurrentVotes)
			case settlement.EventPositionSettled:
				require.Equal(t, 1, closed)
				paid++
			case settlement.EventPoolSettled:
				pools++
			}
		}
		require.Equal(t, 1, *calls)
		expectedSwapReturns(opening).checkEvents(t, result.Events, true)
		require.Equal(t, 1, closed)
		require.Equal(t, len(opening.pools), paid)
		require.Equal(t, len(opening.pools), pools)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		checkClosed(app, app.NewContext(true, header))
	})

	run(func(app *App) {
		calls := registerRehearsalUpgrade(app, plan.Name)
		checkClosed(app, app.NewContext(true, header))
		ctx := nextProtocolBlock(t, app, &header, votes)
		checkClosed(app, ctx)
		repeat, _ := ctx.CacheContext()
		require.Zero(t, *calls)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		again, err := app.runV029Upgrade(repeat, versions, liquidRewardFunding{})
		require.NoError(t, err)
		require.Equal(t, versions, again)
		require.Empty(t, repeat.EventManager().Events())
		checkClosed(app, repeat)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
	})
}

// Calculate the expected receipts from the opening inventory. Bank emits
// four events immediately before each position with a nonzero payout.
type swapReturns struct {
	wallets          map[string]sdk.Coins
	events           []abci.Event
	positions, sends int
}

func expectedSwapReturns(opening swapInventory) swapReturns {
	sender := auth.NewModuleAddress(swap.ModuleName)
	var events []abci.Event
	emit := func(e sdk.Event) { events = append(events, abci.Event(e)) }
	wallets := make(map[string]sdk.Coins)
	var positions, sends int
	for _, id := range slices.Sorted(maps.Keys(opening.pools)) {
		p := opening.pools[id]
		for _, row := range p.allocations {
			owner := row.Owner.String()
			coins := sdk.NewCoins(row.AmountA, row.AmountB)
			wallets[owner] = wallets[owner].Add(coins...)
			if !coins.Empty() {
				emit(bank.NewCoinSpentEvent(sender, coins))
				emit(bank.NewCoinReceivedEvent(row.Owner, coins))
				emit(sdk.NewEvent(bank.EventTypeTransfer, sdk.NewAttribute(bank.AttributeKeyRecipient, owner),
					sdk.NewAttribute(sdk.AttributeKeySender, sender.String()),
					sdk.NewAttribute(sdk.AttributeKeyAmount, coins.String())))
				emit(sdk.NewEvent(sdk.EventTypeMessage, sdk.NewAttribute(sdk.AttributeKeySender, sender.String())))
				sends++
			}
			emit(sdk.NewEvent(settlement.EventPositionSettled,
				sdk.NewAttribute("pool_id", id), sdk.NewAttribute("owner", owner),
				sdk.NewAttribute("shares", row.Shares.String()), sdk.NewAttribute("amount_a", row.AmountA.String()),
				sdk.NewAttribute("amount_b", row.AmountB.String())))
			positions++
		}
		emit(sdk.NewEvent(settlement.EventPoolSettled,
			sdk.NewAttribute("pool_id", id), sdk.NewAttribute("sender", sender.String()),
			sdk.NewAttribute("reserve_a", p.ReservesA.String()), sdk.NewAttribute("reserve_b", p.ReservesB.String()),
			sdk.NewAttribute("total_shares", p.TotalShares.String()),
			sdk.NewAttribute("positions", strconv.Itoa(len(p.positions)))))
	}

	return swapReturns{wallets: wallets, events: sdk.MarkEventsToIndex(events, nil), positions: positions, sends: sends}
}

// Check the actual indexed BeginBlock sequence. No additional sends or
// receipts are allowed after the last pool, including after a restart.
func (r swapReturns) checkEvents(t *testing.T, events []abci.Event, upgrading bool) []abci.Event {
	t.Helper()
	sender := auth.NewModuleAddress(swap.ModuleName).String()
	fromSwap := func(e abci.Event) bool {
		switch e.Type {
		case settlement.EventPositionSettled, settlement.EventPoolSettled:
			return true
		case bank.EventTypeCoinSpent:
			spender, found := sdk.Event(e).GetAttribute(bank.AttributeKeySpender)
			return found && spender.Value == sender
		}
		return false
	}
	start := slices.IndexFunc(events, fromSwap)
	if !upgrading || len(r.events) == 0 {
		require.Equal(t, -1, start, "unexpected Swap event")
		return nil
	}
	require.GreaterOrEqual(t, start, 0, "missing Swap settlement")
	end := start + len(r.events)
	require.LessOrEqual(t, end, len(events))
	for i, want := range r.events {
		require.Equal(t, want, events[start+i], "Swap event %d", i)
	}
	require.False(t, slices.ContainsFunc(events[end:], fromSwap), "extra Swap settlement")
	return events[start:end]
}
