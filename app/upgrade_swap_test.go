package app

import (
	"fmt"
	"maps"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	legacygov "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	committee "github.com/kava-labs/kava/x/committee/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	"github.com/kava-labs/kava/x/swap/settlement"
	swap "github.com/kava-labs/kava/x/swap/types"
)

// Rehearse the ordering in a caller-owned cache. The live upgrade still
// leaves Swap open. The subsequent committee migration has no tokens to tally.
func rehearseSwapSettlement(app *App, ctx sdk.Context) error {
	if err := app.committeeKeeper.RetireTokenCommittees(ctx, app.bankKeeper); err != nil {
		return fmt.Errorf("retire token committees: %w", err)
	}
	key := app.keys[swap.StoreKey]
	if err := settlement.SettlePools(ctx, key, app.appCodec, app.accountKeeper, app.bankKeeper); err != nil {
		return fmt.Errorf("settle Swap: %w", err)
	}
	return nil
}

func swapUpgradeHandler(app *App) upgrade.UpgradeHandler {
	return func(ctx sdk.Context, _ upgrade.Plan, from module.VersionMap) (module.VersionMap, error) {
		ctx, commit := ctx.CacheContext()
		if err := rehearseSwapSettlement(app, ctx); err != nil {
			return nil, err
		}
		out, err := app.runV029Upgrade(ctx, from, liquidRewardFunding{})
		if err != nil {
			return nil, err
		}
		commit()
		return out, nil
	}
}

func TestV029SwapSettlement(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	run := newProtocolAppRunner(t, genesis.ChainID, MakeEncodingConfig())
	var header tmproto.Header
	var votes []abci.VoteInfo
	var owner sdk.AccAddress
	var account auth.AccountI
	var want sdk.Coins
	var params swap.Params
	var plan upgrade.Plan
	checkClosed := func(app *App, ctx sdk.Context) {
		t.Helper()
		require.Equal(t, plan.Height, app.upgradeKeeper.GetDoneHeight(ctx, plan.Name))
		require.Equal(t, params, app.swapKeeper.GetParams(ctx))
		require.Equal(t, account, app.accountKeeper.GetAccount(ctx, owner))
		require.Equal(t, want, app.bankKeeper.GetAllBalances(ctx, owner))
		require.Empty(t, mustReadSwapCustody(t, app, ctx).bank)
		require.Empty(t, app.swapKeeper.GetAllPools(ctx))
		require.Empty(t, app.swapKeeper.GetAllDepositorShares(ctx))
		require.Empty(t, app.committeeKeeper.GetVotes(ctx))
	}

	run(func(app *App) {
		header, votes = initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		// The only LP starts with an Auth account and no Bank balance.
		positions := app.swapKeeper.GetAllDepositorShares(ctx)
		require.Len(t, positions, 4)
		owner = positions[0].Depositor
		account = app.accountKeeper.GetAccount(ctx, owner)
		require.IsType(t, &auth.BaseAccount{}, account)
		require.Empty(t, app.bankKeeper.GetAllBalances(ctx, owner))
		opening := mustReadSwapCustody(t, app, ctx)
		require.Len(t, opening.owners, 1)
		require.Len(t, opening.pools, 4)
		want = opening.bank
		require.Len(t, want, 5)
		require.True(t, want.AmountOf("swp").IsPositive())
		params = app.swapKeeper.GetParams(ctx)

		// Reproduce the old fixture without the LP account on a discarded copy.
		trial, _ := ctx.CacheContext()
		app.accountKeeper.RemoveAccount(trial, account)
		missing := mustReadSwapCustody(t, app, trial)
		require.ErrorContains(t, rehearseSwapSettlement(app, trial), "missing owner")
		require.Empty(t, trial.EventManager().Events())
		require.Equal(t, missing, mustReadSwapCustody(t, app, trial))

		k := app.committeeKeeper
		base := *k.GetCommittees(ctx)[0].(*committee.MemberCommittee).BaseCommittee
		base.ID, base.TallyOption = 40, committee.TALLY_OPTION_DEADLINE
		token := &committee.TokenCommittee{BaseCommittee: &base, Quorum: sdk.MustNewDecFromStr("0.5"), TallyDenom: "swp"}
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
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[committee.ModuleName] = 5
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		handler := swapUpgradeHandler(app)

		// A failure after the last payout must also undo the first tally.
		retry, _ := ctx.CacheContext()
		app.accountKeeper.RemoveAccount(retry, app.accountKeeper.GetModuleAccount(retry, kavadist.KavaDistMacc))
		bad := maps.Clone(versions)
		bad[kavadist.ModuleName] = 1
		_, err = handler(retry, plan, bad)
		require.ErrorContains(t, err, "missing or invalid kavadist module account")
		_, found := k.GetVote(retry, id, owner)
		require.True(t, found)
		require.Equal(t, opening, mustReadSwapCustody(t, app, retry))
		require.Empty(t, app.bankKeeper.GetAllBalances(retry, owner))
		require.Empty(t, retry.EventManager().Events())

		app.upgradeKeeper.SetUpgradeHandler(plan.Name, handler)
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
		require.Equal(t, 1, closed)
		require.Equal(t, len(positions), paid)
		require.Equal(t, len(opening.pools), pools)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		checkClosed(app, app.NewContext(true, header))
	})

	run(func(app *App) {
		app.upgradeKeeper.SetUpgradeHandler(plan.Name, swapUpgradeHandler(app))
		checkClosed(app, app.NewContext(true, header))
		ctx := nextProtocolBlock(t, app, &header, votes)
		checkClosed(app, ctx)
		repeat, _ := ctx.CacheContext()
		require.NoError(t, rehearseSwapSettlement(app, repeat))
		require.Empty(t, repeat.EventManager().Events())
		checkClosed(app, repeat)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
	})
}
