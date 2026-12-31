package app

import (
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	gov "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	earnmodule "github.com/kava-labs/kava/x/earn"
	earn "github.com/kava-labs/kava/x/earn/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	savingskeeper "github.com/kava-labs/kava/x/savings/keeper"
	savings "github.com/kava-labs/kava/x/savings/types"
)

// Check all strategies, including direct Savings deposits and non-bKAVA assets.
// Only read raw HARD deposits here. Accrued interest can change across blocks.
func expectVaultsUnchanged(t *testing.T, app *App, before sdk.Context) func(sdk.Context) {
	t.Helper()
	wantEarn := earnmodule.ExportGenesis(before, app.earnKeeper)
	wantSavings := app.savingsKeeper.GetAllDeposits(before)
	addr := app.accountKeeper.GetModuleAddress(earn.ModuleName)
	wantHARD, supplied := app.hardKeeper.GetDeposit(before, addr)
	return func(ctx sdk.Context) {
		t.Helper()
		ctx, _ = ctx.CacheContext()
		require.Equal(t, wantEarn, earnmodule.ExportGenesis(ctx, app.earnKeeper))
		require.Equal(t, wantSavings, app.savingsKeeper.GetAllDeposits(ctx))
		msg, broken := savingskeeper.AllInvariants(app.savingsKeeper)(ctx)
		require.False(t, broken, msg)
		actual, found := app.hardKeeper.GetDeposit(ctx, addr)
		require.Equal(t, supplied, found)
		require.Equal(t, wantHARD, actual)
	}
}

// The legacy governance route is shared with withdrawals. An approved deposit
// can reach EndBlock without going through transaction validation again.
func TestV029EarnGovernance(t *testing.T) {
	g := internalTestnetGenesis(t)
	withApp := newProtocolAppRunner(t, g.ChainID, MakeEncodingConfig())
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, g)
		ctx := nextProtocolBlock(t, app, &header, votes)
		authority := app.accountKeeper.GetModuleAddress(govtypes.ModuleName)
		fund := app.accountKeeper.GetModuleAccount(ctx, kavadist.FundModuleAccount)
		pool := app.distrKeeper.GetDistributionAccount(ctx)
		amount := ukava(1_000_000)
		coins := sdk.NewCoins(amount)
		// There must be enough funds for both proposals to succeed on the old binary.
		chain := TestApp{App: *app}
		require.NoError(t, chain.FundModuleAccount(ctx, pool.GetName(), coins))
		fees := app.distrKeeper.GetFeePool(ctx)
		fees.CommunityPool = fees.CommunityPool.Add(sdk.NewDecCoinFromCoin(amount))
		app.distrKeeper.SetFeePool(ctx, fees)
		require.NoError(t, chain.FundModuleAccount(ctx, fund.GetName(), coins))
		seedEarnVaults(t, app, ctx, fund.GetAddress(), coins, nil)

		deposit := earn.NewCommunityPoolDepositProposal("Deposit", "Deposit into Earn", amount)
		withdraw := earn.NewCommunityPoolWithdrawProposal("Withdraw", "Withdraw from Earn", amount)
		entry, err := gov.NewLegacyContent(deposit, authority.String())
		require.NoError(t, err)
		exit, err := gov.NewLegacyContent(withdraw, authority.String())
		require.NoError(t, err)
		start := ctx.BlockTime()
		for i, msg := range []sdk.Msg{entry, exit} {
			// Withdraw the fund's position at U-1. Keep the queued
			// deposit active until EndBlock at the upgrade height.
			end := start.Add(time.Second)
			if i == 0 {
				end = start.Add(7 * time.Second)
			}
			id := uint64(i + 1)
			p, err := gov.NewProposal([]sdk.Msg{msg}, id, start, end, "", "Earn", "Pending proposal", authority)
			require.NoError(t, err)
			p.Status, p.VotingStartTime, p.VotingEndTime = gov.StatusVotingPeriod, &start, &end
			app.govKeeper.SetProposal(ctx, p)
			app.govKeeper.InsertActiveProposalQueue(ctx, id, end)
			app.stakingKeeper.IterateBondedValidatorsByPower(ctx, func(_ int64, v staking.ValidatorI) bool {
				vote := gov.NewVote(id, sdk.AccAddress(v.GetOperator()), gov.NewNonSplitVoteOption(gov.OptionYes), "")
				app.govKeeper.SetVote(ctx, vote)
				return false
			})
		}
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[savings.ModuleName] = 1
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		// Paying the fund directly would bypass Distribution's fee pool.
		// Require the governance withdrawal to resolve it before settlement.
		trial, _ := ctx.CacheContext()
		unchanged := expectVaultsUnchanged(t, app, ctx)
		_, err = app.runV029Upgrade(trial, versions, liquidRewardFunding{})
		require.ErrorContains(t, err, "module owner "+fund.GetAddress().String())
		require.Empty(t, trial.EventManager().Events())
		unchanged(trial)
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, upgrade.Plan{Name: t.Name(), Height: header.Height + 2}))
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		ctx = nextProtocolBlock(t, app, &header, votes)
		before := app.distrKeeper.GetFeePool(ctx).CommunityPool
		balance := app.bankKeeper.GetAllBalances(ctx, pool.GetAddress())
		require.ErrorIs(t, deposit.ValidateBasic(), sdkerrors.ErrNotSupported)
		handler := app.govKeeper.LegacyRouter().GetRoute(deposit.ProposalRoute())
		require.ErrorIs(t, handler(ctx, deposit), sdkerrors.ErrNotSupported)
		_, err = app.govKeeper.SubmitProposal(ctx, []sdk.Msg{entry}, "", "Deposit", "Deposit into Earn", authority)
		require.ErrorIs(t, err, govtypes.ErrInvalidProposalContent)
		require.Equal(t, before, app.distrKeeper.GetFeePool(ctx).CommunityPool)
		require.Equal(t, balance, app.bankKeeper.GetAllBalances(ctx, pool.GetAddress()))

		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		ctx = app.NewContext(true, header)
		for i, status := range []gov.ProposalStatus{gov.StatusVotingPeriod, gov.StatusPassed} {
			p, found := app.govKeeper.GetProposal(ctx, uint64(i+1))
			require.True(t, found)
			require.Equal(t, status, p.Status)
		}
		require.Equal(t, before.Add(sdk.NewDecCoinFromCoin(amount)), app.distrKeeper.GetFeePool(ctx).CommunityPool)
		require.Equal(t, balance.Add(amount), app.bankKeeper.GetAllBalances(ctx, pool.GetAddress()))
		require.Empty(t, app.bankKeeper.GetAllBalances(ctx, fund.GetAddress()))
		_, found := app.earnKeeper.GetVaultAccountShares(ctx, fund.GetAddress())
		require.False(t, found)
		_, found = app.savingsKeeper.GetDeposit(ctx, app.accountKeeper.GetModuleAddress(earn.ModuleName))
		require.False(t, found)

		calls := registerRehearsalUpgrade(app, t.Name())
		ctx = nextProtocolBlock(t, app, &header, votes)
		require.Equal(t, 1, *calls)
		requireRetiredSubspace(t, app, ctx, savings.ModuleName)
		require.Empty(t, app.savingsKeeper.GetAllDeposits(ctx))
		require.ErrorIs(t, handler(ctx, deposit), sdkerrors.ErrNotSupported)
		before = app.distrKeeper.GetFeePool(ctx).CommunityPool
		balance = app.bankKeeper.GetAllBalances(ctx, pool.GetAddress())
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		ctx = app.NewContext(true, header)
		p, found := app.govKeeper.GetProposal(ctx, 1)
		require.True(t, found)
		require.Equal(t, gov.StatusFailed, p.Status)
		require.Equal(t, before, app.distrKeeper.GetFeePool(ctx).CommunityPool)
		require.Equal(t, balance, app.bankKeeper.GetAllBalances(ctx, pool.GetAddress()))
		require.Empty(t, app.bankKeeper.GetAllBalances(ctx, fund.GetAddress()))
		_, found = app.earnKeeper.GetVaultAccountShares(ctx, fund.GetAddress())
		require.False(t, found)
		require.Empty(t, app.savingsKeeper.GetAllDeposits(ctx))
	})
}
