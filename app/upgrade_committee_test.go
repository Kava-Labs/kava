package app

import (
	"maps"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	gov "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	legacygov "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	change "github.com/cosmos/cosmos-sdk/x/params/types/proposal"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	committee "github.com/kava-labs/kava/x/committee/types"
	hard "github.com/kava-labs/kava/x/hard/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
)

// Exercise the same member committee that schedules upgrades in kvtool. A
// token proposal due on the upgrade block must close before Committee runs.
func TestV029CommitteeRetirement(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	run := newProtocolAppRunner(t, genesis.ChainID, MakeEncodingConfig())
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		k := app.committeeKeeper
		members := k.GetCommittees(ctx)
		require.Len(t, members, 3)
		for _, c := range members {
			require.IsType(t, &committee.MemberCommittee{}, c)
		}
		god, found := k.GetCommittee(ctx, 3)
		require.True(t, found)
		member := god.GetMembers()[0]
		plan := upgrade.Plan{Name: t.Name(), Height: header.Height + 2}
		proposal := upgrade.NewSoftwareUpgradeProposal("Upgrade", "Rehearsal", plan)
		id, err := k.SubmitProposal(ctx, member, god.GetID(), proposal)
		require.NoError(t, err)
		require.NoError(t, k.AddVote(ctx, id, member, committee.VOTE_TYPE_YES))
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()

		ctx = nextProtocolBlock(t, app, &header, votes)
		scheduled, found := app.upgradeKeeper.GetUpgradePlan(ctx)
		require.True(t, found)
		require.Equal(t, plan, scheduled)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[committee.ModuleName] = 5
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		calls := registerRehearsalUpgrade(app, plan.Name)

		// Give the voter a majority of SWP. A change to a live parameter
		// would have passed under the old rules, alongside the member proposal.
		balance := app.bankKeeper.GetSupply(ctx, "swp").AddAmount(sdk.OneInt())
		require.NoError(t, TestApp{App: *app}.FundAccount(ctx, member, sdk.NewCoins(balance)))
		minimum := app.hardKeeper.GetParams(ctx).MinimumBorrowUSDValue
		update := change.NewParameterChangeProposal("Minimum", "Change HARD minimum borrow value", []change.ParamChange{
			change.NewParamChange(hard.ModuleName, string(hard.KeyMinimumBorrowUSDValue), `"12.000000000000000000"`),
		})
		require.NoError(t, k.ValidatePubProposal(ctx, update))
		require.False(t, minimum.Equal(sdk.NewDec(12)))
		base := *god.(*committee.MemberCommittee).BaseCommittee
		base.ID, base.TallyOption = 40, committee.TALLY_OPTION_DEADLINE
		token := &committee.TokenCommittee{BaseCommittee: &base, Quorum: sdk.MustNewDecFromStr("0.5"), TallyDenom: "swp"}
		k.SetCommittee(ctx, token)
		tokenID, err := k.StoreNewProposal(ctx, update, token.ID, ctx.BlockTime().Add(time.Second))
		require.NoError(t, err)
		k.SetVote(ctx, committee.NewVote(tokenID, member, committee.VOTE_TYPE_YES))
		memberID, err := k.SubmitProposal(ctx, member, god.GetID(), legacygov.NewTextProposal("Live", "Member proposal"))
		require.NoError(t, err)
		require.NoError(t, k.AddVote(ctx, memberID, member, committee.VOTE_TYPE_YES))
		// A later migration failure must roll back the closure and its event.
		retry, _ := ctx.CacheContext()
		app.accountKeeper.RemoveAccount(retry, app.accountKeeper.GetModuleAccount(retry, kavadist.KavaDistMacc))
		bad := maps.Clone(versions)
		bad[kavadist.ModuleName] = 1
		_, err = app.runV029Upgrade(retry, bad, liquidRewardFunding{})
		require.ErrorContains(t, err, "missing or invalid kavadist module account")
		_, found = k.GetCommittee(retry, token.ID)
		require.True(t, found)
		_, found = k.GetProposal(retry, tokenID)
		require.True(t, found)
		_, found = k.GetVote(retry, tokenID, member)
		require.True(t, found)
		require.Empty(t, retry.EventManager().Events())

		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()

		header.Height++
		header.Time = header.Time.Add(6 * time.Second)
		result := app.BeginBlock(abci.RequestBeginBlock{Header: header, LastCommitInfo: abci.CommitInfo{Votes: votes}})
		require.Equal(t, 1, *calls)
		var closed []string
		for _, ev := range result.Events {
			if ev.Type == committee.EventTypeProposalClose {
				outcome, ok := sdk.Event(ev).GetAttribute(committee.AttributeKeyProposalOutcome)
				require.True(t, ok)
				closed = append(closed, outcome.Value)
			}
		}
		require.Equal(t, []string{committee.Failed.String(), committee.Passed.String()}, closed)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		ctx = app.NewContext(true, header)
		require.Equal(t, uint64(7), app.upgradeKeeper.GetModuleVersionMap(ctx)[committee.ModuleName])
		require.Equal(t, members, k.GetCommittees(ctx))
		require.Empty(t, k.GetProposals(ctx))
		require.Empty(t, k.GetVotes(ctx))
		require.Equal(t, minimum, app.hardKeeper.GetParams(ctx).MinimumBorrowUSDValue)
		require.Equal(t, balance, app.bankKeeper.GetBalance(ctx, member, "swp"))
		_, err = k.SubmitProposal(ctx, member, token.ID, update)
		require.ErrorIs(t, err, committee.ErrUnknownCommittee)
		require.ErrorIs(t, k.AddVote(ctx, tokenID, member, committee.VOTE_TYPE_YES), committee.ErrUnknownProposal)
	})
}

// Queue a unanimous KAVA proposal from the old binary, due at cutover.
func queueV029Proposal(t *testing.T, app *App, ctx sdk.Context, member sdk.AccAddress, id uint64, msgs ...sdk.Msg) {
	t.Helper()
	k := app.govKeeper
	start, end := ctx.BlockTime(), ctx.BlockTime().Add(time.Second)
	p, err := gov.NewProposal(msgs, id, start, end, "", "Change", "Bundle", member)
	require.NoError(t, err)
	p.Status, p.VotingStartTime, p.VotingEndTime = gov.StatusVotingPeriod, &start, &end
	k.SetProposal(ctx, p)
	k.InsertActiveProposalQueue(ctx, id, end)
	_, err = k.AddDeposit(ctx, id, member, k.GetParams(ctx).MinDeposit)
	require.NoError(t, err)
	app.stakingKeeper.IterateBondedValidatorsByPower(ctx, func(_ int64, v staking.ValidatorI) bool {
		k.SetVote(ctx, gov.NewVote(id, sdk.AccAddress(v.GetOperator()), gov.NewNonSplitVoteOption(gov.OptionYes), ""))
		return false
	})
}

// A queued KAVA proposal can contain a committee change alongside other
// actions. Leave voting and deposits to x/gov and reject the entire execution.
func TestV029QueuedTokenCommitteeChange(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	cfg := MakeEncodingConfig()
	run := newProtocolAppRunner(t, genesis.ChainID, cfg)
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		k := app.govKeeper
		authority := k.GetGovernanceAccount(ctx).GetAddress().String()
		before := app.committeeKeeper.GetCommittees(ctx)
		member := before[0].GetMembers()[0]
		original := before[0].(*committee.MemberCommittee)
		token := &committee.TokenCommittee{BaseCommittee: original.BaseCommittee, Quorum: sdk.OneDec(), TallyDenom: "other"}
		restore := committee.MustNewCommitteeChangeProposal("Restore", "Replace member voting", token)
		restoreMsg, err := gov.NewLegacyContent(&restore, authority)
		require.NoError(t, err)
		remove := committee.NewCommitteeDeleteProposal("Delete", "Delete another committee", before[1].GetID())
		removeMsg, err := gov.NewLegacyContent(&remove, authority)
		require.NoError(t, err)

		// Archived nested content still unpacks, including committee permissions.
		submit, err := gov.NewMsgSubmitProposal([]sdk.Msg{restoreMsg}, nil, member.String(), "", "Restore", "Voting")
		require.NoError(t, err)
		builder := cfg.TxConfig.NewTxBuilder()
		require.NoError(t, builder.SetMsgs(submit))
		data, err := cfg.TxConfig.TxEncoder()(builder.GetTx())
		require.NoError(t, err)
		tx, err := cfg.TxConfig.TxDecoder()(data)
		require.NoError(t, err)
		msgs, err := tx.GetMsgs()[0].(*gov.MsgSubmitProposal).GetMsgs()
		require.NoError(t, err)
		content, err := gov.LegacyContentFromMessage(msgs[0].(*gov.MsgExecLegacyContent))
		require.NoError(t, err)
		got := content.(*committee.CommitteeChangeProposal).GetNewCommittee()
		require.IsType(t, token, got)
		require.Equal(t, token.GetPermissions(), got.GetPermissions())
		require.ErrorIs(t, content.ValidateBasic(), committee.ErrInvalidCommittee)

		const id = 42
		opening := app.bankKeeper.GetBalance(ctx, member, "ukava")
		queueV029Proposal(t, app, ctx, member, id, removeMsg, restoreMsg)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[committee.ModuleName] = 5
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, upgrade.Plan{Name: t.Name(), Height: header.Height + 1}))
		calls := registerRehearsalUpgrade(app, t.Name())
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()

		ctx = nextProtocolBlock(t, app, &header, votes)
		require.Equal(t, 1, *calls)
		_, found := k.GetDeposit(ctx, id, member)
		require.True(t, found)
		_, err = k.SubmitProposal(ctx, msgs, "", "Restore", "Voting", member)
		require.ErrorIs(t, err, govtypes.ErrInvalidProposalContent)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()

		ctx = app.NewContext(true, header)
		result, found := k.GetProposal(ctx, id)
		require.True(t, found)
		require.Equal(t, gov.StatusFailed, result.Status)
		require.Equal(t, before, app.committeeKeeper.GetCommittees(ctx))
		_, found = k.GetDeposit(ctx, id, member)
		require.False(t, found)
		require.Equal(t, opening, app.bankKeeper.GetBalance(ctx, member, "ukava"))
	})
}
