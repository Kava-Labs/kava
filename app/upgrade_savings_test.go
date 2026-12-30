package app

import (
	"fmt"
	"maps"
	"math/big"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	legacygov "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	bep3 "github.com/kava-labs/kava/x/bep3/types"
	committee "github.com/kava-labs/kava/x/committee/types"
	earnkeeper "github.com/kava-labs/kava/x/earn/keeper"
	"github.com/kava-labs/kava/x/earn/settlement"
	earn "github.com/kava-labs/kava/x/earn/types"
	evmutil "github.com/kava-labs/kava/x/evmutil/types"
	hard "github.com/kava-labs/kava/x/hard/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savingskeeper "github.com/kava-labs/kava/x/savings/keeper"
	savings "github.com/kava-labs/kava/x/savings/types"
	swapsettlement "github.com/kava-labs/kava/x/swap/settlement"
	swap "github.com/kava-labs/kava/x/swap/types"
)

func savingsSettlement(app *App) settlement.SavingsSettlement {
	return settlement.SavingsSettlement{
		EarnKey: app.keys[earn.StoreKey], SavingsKey: app.keys[savings.StoreKey], HardKey: app.keys[hard.StoreKey],
		Codec: app.appCodec, Vaults: &app.earnKeeper, Accounts: app.accountKeeper, Bank: app.bankKeeper,
	}
}

// Run the preceding settlements in the caller's trial cache. The regular
// upgrade does not call Savings settlement.
func beforeSavings(app *App, ctx sdk.Context, from module.VersionMap) error {
	// Missing modules would be initialized from genesis by RunMigrations.
	current := app.mm.GetVersionMap()
	for _, name := range []string{bep3.ModuleName, committee.ModuleName, swap.ModuleName,
		earn.ModuleName, savings.ModuleName, hard.ModuleName} {
		if v := from[name]; v == 0 || v > current[name] {
			return fmt.Errorf("unexpected %s consensus version %d", name, v)
		}
	}
	if err := app.committeeKeeper.RetireTokenCommittees(ctx, app.bankKeeper); err != nil {
		return fmt.Errorf("retire token committees: %w", err)
	}
	if from[swap.ModuleName] == 1 {
		key := app.keys[swap.StoreKey]
		if err := swapsettlement.SettlePools(ctx, key, app.appCodec, app.accountKeeper, app.bankKeeper); err != nil {
			return fmt.Errorf("settle Swap: %w", err)
		}
	}
	return nil
}

// Only synthetic networks commit these returns. The existing coordinator
// finds no token committees or Swap positions left and runs migrations once.
func savingsUpgradeHandler(app *App, retained sdk.Coins, funding liquidRewardFunding) upgrade.UpgradeHandler {
	return func(ctx sdk.Context, _ upgrade.Plan, from module.VersionMap) (module.VersionMap, error) {
		ctx, commit := ctx.CacheContext()
		if err := beforeSavings(app, ctx, from); err != nil {
			return nil, err
		}
		if err := savingsSettlement(app).Settle(ctx, retained); err != nil {
			return nil, fmt.Errorf("settle Savings: %w", err)
		}
		versions, err := app.runV029Upgrade(ctx, from, funding)
		if err != nil {
			return nil, err
		}
		commit()
		return versions, nil
	}
}

// Alice receives ukava from Swap, direct Savings and Earn. She also holds
// locked ukava, bKAVA and a HARD claim. The second validator's
// bKAVA belongs to no active vault and must stay in Savings under Earn.
func TestV029SavingsSettlement(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	run := newProtocolAppRunner(t, genesis.ChainID, config)
	var header tmproto.Header
	var votes []abci.VoteInfo
	var plan upgrade.Plan
	var f bkavaFixture
	var retained sdk.Coins
	var lent hard.Deposit
	var funding liquidRewardFunding
	var pools swapReturns
	var saved savingsReturns
	var checkWallets func(*App, sdk.Context) (int, []byte)
	locked := sdk.NewCoins(ukava(1_000_000))
	check := func(app *App, ctx sdk.Context) {
		t.Helper()
		require.Equal(t, plan.Height, app.upgradeKeeper.GetDoneHeight(ctx, plan.Name))
		requireSwapRetired(t, app, ctx)
		requireRetiredSubspace(t, app, ctx, savings.ModuleName)
		checkRepairInvariants(t, app, ctx)
		checkSavingsInvariants(t, app, ctx)
		rows, _ := checkWallets(app, ctx)
		require.Equal(t, 7, rows)
		require.Equal(t, locked, app.bankKeeper.LockedCoins(ctx, f.alice.addr))
		// 1 KAVA previously spendable, 5,000 from Swap, 0.1 direct and 0.2 via Earn.
		require.Equal(t, ukava(5_001_300_000), app.bankKeeper.SpendableCoin(ctx, f.alice.addr, "ukava"))
		f.checkVotingPower(t, app, ctx, 20)
		require.Equal(t, f.coin(20), app.bankKeeper.GetBalance(ctx, f.alice.addr, f.denom))
		require.Equal(t, f.coin(5), app.bankKeeper.GetBalance(ctx, f.bob, f.denom))
		require.Equal(t, f.coin(25), app.bankKeeper.GetSupply(ctx, f.denom))
		custody, err := readBKAVACustody(app, ctx)
		require.NoError(t, err)
		require.Equal(t, sdk.ZeroInt(), custody.byDenom[f.denom].uncovered())
		inv := mustReadEarnCustody(t, app, ctx)
		require.Equal(t, retained, inv.unmatched)
		require.Equal(t, retained, inv.bank)
		require.Empty(t, inv.direct)
		require.Len(t, inv.vaults, 1)
		stored, found := app.hardKeeper.GetDeposit(ctx, lent.Depositor)
		require.True(t, found)
		require.Equal(t, lent, stored)
		queries := savingskeeper.NewQueryServerImpl(app.savingsKeeper)
		deposits, err := queries.Deposits(sdk.WrapSDKContext(ctx), &savings.QueryDepositsRequest{})
		require.NoError(t, err)
		require.Equal(t, savings.Deposits{savings.NewDeposit(lent.Depositor, retained)}, deposits.Deposits)
		supply, err := queries.TotalSupply(sdk.WrapSDKContext(ctx), &savings.QueryTotalSupplyRequest{})
		require.NoError(t, err)
		require.Equal(t, sdk.NewCoins(sdk.NewInt64Coin("bkava", 1_000_000)), supply.Result)
		share, err := earnkeeper.NewQueryServerImpl(app.earnKeeper).Deposits(sdk.WrapSDKContext(ctx),
			&earn.QueryDepositsRequest{Depositor: f.alice.addr.String()})
		require.NoError(t, err)
		require.Len(t, share.Deposits, 1)
		require.Equal(t, earn.VaultShares{earn.NewVaultShare("usdx", sdk.NewDec(5_000_000))}, share.Deposits[0].Shares)
	}

	run(func(app *App) {
		header, votes = initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		// The 25 bKAVA in circulation have only 24 KAVA of backing.
		f = seedBKAVAWithBacking(t, app, ctx, config.TxConfig, 24_000_000)
		funds := TestApp{App: *app}
		require.NoError(t, funds.FundModuleAccount(ctx, liquid.ModuleName, sdk.NewCoins(ukava(1_000_000))))
		funding = repairFunding(ctx, 1_000_000)
		other, ok := app.stakingKeeper.GetValidatorByConsAddr(ctx, votes[1].Validator.Address)
		require.True(t, ok)
		seedLiquidDelegation(t, app, ctx, other, 1_000_000)
		retained = sdk.NewCoins(sdk.NewInt64Coin(app.liquidKeeper.GetLiquidStakingTokenDenom(other.GetOperator()), 1_000_000))
		require.NoError(t, funds.FundModuleAccount(ctx, savings.ModuleName, retained))
		addr := app.accountKeeper.GetModuleAddress(earn.ModuleName)
		require.NoError(t, funds.FundModuleAccount(ctx, savings.ModuleName, sdk.NewCoins(ukava(300_000))))
		app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(f.alice.addr, sdk.NewCoins(f.coin(4), ukava(100_000))))
		app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(addr, retained.Add(f.coin(15), ukava(200_000))))
		kavaVault := earn.NewVaultRecord("ukava", sdk.NewDec(200_000))
		app.earnKeeper.SetVaultRecord(ctx, kavaVault)
		coins := sdk.NewCoins(usdx(5_000_000))
		require.NoError(t, funds.FundModuleAccount(ctx, earn.ModuleName, coins))
		require.NoError(t, app.hardKeeper.Deposit(ctx, addr, coins))
		lent, ok = app.hardKeeper.GetDeposit(ctx, addr)
		require.True(t, ok)
		usdxVault := earn.NewVaultRecord("usdx", sdk.NewDec(5_000_000))
		app.earnKeeper.SetVaultRecord(ctx, usdxVault)
		r, ok := app.earnKeeper.GetVaultShareRecord(ctx, f.alice.addr)
		require.True(t, ok)
		r.Shares = r.Shares.Add(kavaVault.TotalShares, usdxVault.TotalShares)
		app.earnKeeper.SetVaultShareRecord(ctx, r)

		lp, err := sdk.AccAddressFromBech32("kava173w2zz287s36ewnnkf4mjansnthnnsz7rtrxqc")
		require.NoError(t, err)
		restoreSwapPools(t, app, ctx, lp, f.alice.addr)
		acc := app.accountKeeper.GetAccount(ctx, f.alice.addr)
		holder := auth.NewBaseAccount(f.alice.addr, acc.GetPubKey(), acc.GetAccountNumber(), acc.GetSequence())
		periods := vesting.Periods{{Length: 3600, Amount: locked}}
		app.accountKeeper.SetAccount(ctx, vesting.NewPeriodicVestingAccount(holder, locked, ctx.BlockTime().Unix(), periods))

		// A tiny share earns a zero receipt without a Bank transfer.
		setShares := func(owner sdk.AccAddress, shares sdk.Dec) {
			s := earn.NewVaultShares(earn.NewVaultShare(f.denom, shares))
			app.earnKeeper.SetVaultShareRecord(ctx, earn.NewVaultShareRecord(owner, s))
		}
		setShares(f.bob, sdk.NewDec(4_000_000).Sub(sdk.SmallestDec()))
		setShares(lp, sdk.SmallestDec())
		pools = expectedSwapReturns(mustReadSwapCustody(t, app, ctx))
		saved = expectedSavingsReturns(app, ctx, mustReadEarnCustody(t, app, ctx))
		require.Contains(t, saved.wallets, string(lp))
		require.Empty(t, saved.wallets[string(lp)])
		require.Equal(t, 4, saved.sends)
		checkWallets = expectWalletReturns(t, app, ctx, pools, saved)

		base := *app.committeeKeeper.GetCommittees(ctx)[0].(*committee.MemberCommittee).BaseCommittee
		base.ID, base.TallyOption = 40, committee.TALLY_OPTION_DEADLINE
		token := &committee.TokenCommittee{
			BaseCommittee: &base, Quorum: sdk.MustNewDecFromStr("0.5"), TallyDenom: f.denom,
		}
		app.committeeKeeper.SetCommittee(ctx, token)
		proposal := legacygov.NewTextProposal("Open", "Close before settlement")
		id, err := app.committeeKeeper.StoreNewProposal(ctx, proposal, token.ID, ctx.BlockTime().Add(time.Hour))
		require.NoError(t, err)
		app.committeeKeeper.SetVote(ctx, committee.NewVote(id, f.alice.addr, committee.VOTE_TYPE_YES))
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[swap.ModuleName], versions[committee.ModuleName] = 1, 5
		versions[savings.ModuleName], versions[kavadist.ModuleName] = 1, 1
		ctx.KVStore(app.keys[params.StoreKey]).Set([]byte("savings/SupportedDenoms"), []byte(`["bkava","ukava"]`))
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		plan = upgrade.Plan{Name: t.Name(), Height: header.Height + 1}
		handler := savingsUpgradeHandler(app, retained, funding)

		checkSavingsVersions(t, app, ctx, plan, handler)

		// A late migration failure rolls back both sets of payouts and
		// the prior committee closure, including their events.
		retry, _ := ctx.CacheContext()
		account := app.accountKeeper.GetModuleAccount(retry, kavadist.KavaDistMacc)
		app.accountKeeper.RemoveAccount(retry, account)
		opening := mustReadSwapCustody(t, app, retry)
		vaultsUnchanged := expectVaultsUnchanged(t, app, retry)
		_, err = handler(retry, plan, versions)
		require.ErrorContains(t, err, "missing or invalid kavadist module account")
		require.Empty(t, retry.EventManager().Events())
		require.Equal(t, opening, mustReadSwapCustody(t, app, retry))
		vaultsUnchanged(retry)
		require.Equal(t, app.bankKeeper.GetAllBalances(ctx, f.alice.addr), app.bankKeeper.GetAllBalances(retry, f.alice.addr))
		require.Empty(t, app.bankKeeper.GetAllBalances(retry, lp))
		require.Len(t, app.committeeKeeper.GetProposalsByCommittee(retry, token.ID), 1)
		_, ok = app.committeeKeeper.GetVote(retry, id, f.alice.addr)
		require.True(t, ok)
		app.accountKeeper.SetModuleAccount(retry, account)
		clean, _ := ctx.CacheContext()
		want, err := handler(clean, plan, versions)
		require.NoError(t, err)
		got, err := handler(retry, plan, versions)
		require.NoError(t, err)
		require.Equal(t, want, got)
		require.Equal(t, clean.EventManager().Events(), retry.EventManager().Events())
		for name, key := range app.keys {
			left, right := sdk.DiffKVStores(clean.KVStore(key), retry.KVStore(key), nil)
			require.Empty(t, left, name)
			require.Empty(t, right, name)
		}

		app.upgradeKeeper.SetUpgradeHandler(plan.Name, handler)
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		header.Height++
		header.Time = header.Time.Add(6 * time.Second)
		result := app.BeginBlock(abci.RequestBeginBlock{Header: header, LastCommitInfo: abci.CommitInfo{Votes: votes}})
		pools.checkEvents(t, result.Events, true)
		paid := saved.checkEvents(t, result.Events, true)
		// Four Bank sends, four positions (including the zero), two vaults and one direct deposit.
		require.Len(t, paid, 4*4+4+2+1)
		checkSavingsOrder(t, app, result.Events, id, f.coin(6))
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		check(app, app.NewContext(true, header))
	})

	run(func(app *App) {
		handler := savingsUpgradeHandler(app, retained, funding)
		app.upgradeKeeper.SetUpgradeHandler(plan.Name, handler)
		check(app, app.NewContext(true, header))
		header.Height++
		header.Time = header.Time.Add(6 * time.Second)
		result := app.BeginBlock(abci.RequestBeginBlock{Header: header, LastCommitInfo: abci.CommitInfo{Votes: votes}})
		pools.checkEvents(t, result.Events, false)
		saved.checkEvents(t, result.Events, false)
		ctx := app.NewContext(false, header)
		check(app, ctx)
		repeat, _ := ctx.CacheContext()
		versions := app.upgradeKeeper.GetModuleVersionMap(repeat)
		again, err := handler(repeat, plan, versions)
		require.NoError(t, err)
		require.Equal(t, versions, again)
		require.Empty(t, repeat.EventManager().Events())
		check(app, repeat)

		// No second payout. A separate HARD withdrawal still succeeds.
		alice := f.alice
		unsave := savings.NewMsgWithdraw(alice.addr, sdk.NewCoins(f.coin(4)))
		res := alice.tryDeliver(t, app, ctx, &unsave)
		require.Equal(t, savings.ErrNoDepositFound.Codespace(), res.Codespace, res.Log)
		require.Equal(t, savings.ErrNoDepositFound.ABCICode(), res.Code, res.Log)
		res = alice.tryDeliver(t, app, ctx, earn.NewMsgWithdraw(alice.addr.String(), f.coin(10), earn.STRATEGY_TYPE_SAVINGS))
		require.Equal(t, earn.ErrVaultRecordNotFound.Codespace(), res.Codespace, res.Log)
		require.Equal(t, earn.ErrVaultRecordNotFound.ABCICode(), res.Code, res.Log)
		before := app.bankKeeper.GetBalance(ctx, alice.addr, "usdx")
		alice.deliver(t, app, ctx, earn.NewMsgWithdraw(alice.addr.String(), usdx(5_000_000), earn.STRATEGY_TYPE_HARD))
		require.Equal(t, before.Add(usdx(5_000_000)), app.bankKeeper.GetBalance(ctx, alice.addr, "usdx"))
		require.Equal(t, f.coin(20), app.bankKeeper.GetBalance(ctx, alice.addr, f.denom))
		checkSavingsInvariants(t, app, ctx)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
	})
}

func checkSavingsVersions(t *testing.T, app *App, ctx sdk.Context, plan upgrade.Plan, handler upgrade.UpgradeHandler) {
	t.Helper()
	versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
	for _, name := range []string{bep3.ModuleName, committee.ModuleName, swap.ModuleName,
		earn.ModuleName, savings.ModuleName, hard.ModuleName} {
		trial, _ := ctx.CacheContext()
		invalid := maps.Clone(versions)
		delete(invalid, name)
		_, err := handler(trial, plan, invalid)
		require.ErrorContains(t, err, "unexpected "+name+" consensus version 0")
		invalid[name] = app.mm.GetVersionMap()[name] + 1
		_, err = handler(trial, plan, invalid)
		require.ErrorContains(t, err, "unexpected "+name+" consensus version")
		require.Empty(t, trial.EventManager().Events())
	}
}

// The vote counts only the opening wallet balance, before either return.
func checkSavingsOrder(t *testing.T, app *App, block []abci.Event, id uint64, weight sdk.Coin) {
	t.Helper()
	var events []string
	for _, ev := range block {
		switch ev.Type {
		case committee.EventTypeProposalClose:
			attr, ok := sdk.Event(ev).GetAttribute(committee.AttributeKeyProposalTally)
			require.True(t, ok)
			var tally committee.QueryTallyResponse
			require.NoError(t, app.appCodec.UnmarshalJSON([]byte(attr.Value), &tally))
			require.Equal(t, id, tally.ProposalID)
			require.Equal(t, sdk.NewDecFromInt(weight.Amount), tally.YesVotes)
			events = append(events, ev.Type)
		case swapsettlement.EventPositionSettled:
			require.NotEmpty(t, events)
			require.Equal(t, committee.EventTypeProposalClose, events[0])
		case swapsettlement.EventPoolSettled,
			settlement.EventPositionSettled, settlement.EventVaultSettled, settlement.EventDepositSettled,
			repairEvent, repairSummaryEvent:
			events = append(events, ev.Type)
		}
	}
	require.Equal(t, []string{
		committee.EventTypeProposalClose,
		swapsettlement.EventPoolSettled, swapsettlement.EventPoolSettled,
		swapsettlement.EventPoolSettled, swapsettlement.EventPoolSettled,
		settlement.EventPositionSettled, settlement.EventPositionSettled, settlement.EventPositionSettled,
		settlement.EventVaultSettled, settlement.EventPositionSettled, settlement.EventVaultSettled,
		settlement.EventDepositSettled, repairEvent, repairSummaryEvent,
	}, events)
}

func checkSavingsInvariants(t *testing.T, app *App, ctx sdk.Context) {
	t.Helper()
	for _, check := range []sdk.Invariant{
		earnkeeper.AllInvariants(app.earnKeeper), savingskeeper.AllInvariants(app.savingsKeeper),
	} {
		msg, broken := check(ctx)
		require.False(t, broken, msg)
	}
}

// Savings and a direct depositor can hold the same validator token.
// Verify the native holder index when a conversion is enabled and part
// or all of the balance must stay under Earn.
func TestV029SavingsConversion(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	run := newProtocolAppRunner(t, genesis.ChainID, MakeEncodingConfig())
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		owner := sdk.AccAddress("conversion recipient")
		app.accountKeeper.SetAccount(ctx, app.accountKeeper.NewAccountWithAddress(ctx, owner))
		depositor := app.accountKeeper.GetModuleAccount(ctx, earn.ModuleName).GetAddress()
		sender := app.accountKeeper.GetModuleAddress(savings.ModuleName)
		val, ok := app.stakingKeeper.GetValidatorByConsAddr(ctx, votes[0].Validator.Address)
		require.True(t, ok)
		denom := app.liquidKeeper.GetLiquidStakingTokenDenom(val.GetOperator())
		const total = 46
		seedLiquidDelegation(t, app, ctx, val, total)
		k := app.evmutilKeeper
		contract, err := k.DeployTestMintableERC20Contract(ctx, denom, "TEST", 6)
		require.NoError(t, err)
		pairs := k.GetParams(ctx)
		pairs.EnabledConversionPairs = evmutil.NewConversionPairs(evmutil.NewConversionPair(contract, denom))
		k.SetParams(ctx, pairs)
		module := evmutil.NewInternalEVMAddress(evmutil.ModuleEVMAddress)
		require.NoError(t, k.MintERC20(ctx, contract, module, big.NewInt(total)))
		funds := TestApp{App: *app}
		coins := func(n int64) sdk.Coins { return sdk.NewCoins(sdk.NewInt64Coin(denom, n)) }
		require.NoError(t, funds.FundModuleAccount(ctx, savings.ModuleName, coins(total)))
		for _, n := range []int64{0, 9, total} {
			before, _ := ctx.CacheContext()
			direct, retained := coins(n), coins(total-n)
			if !direct.Empty() {
				app.savingsKeeper.SetDeposit(before, savings.NewDeposit(owner, direct))
			}
			if !retained.Empty() {
				app.savingsKeeper.SetDeposit(before, savings.NewDeposit(depositor, retained))
			}
			after, _ := before.CacheContext()
			require.NoError(t, savingsSettlement(app).Settle(after, retained))
			require.Equal(t, retained.String(), app.bankKeeper.GetAllBalances(after, sender).String())
			require.Equal(t, direct.String(), app.bankKeeper.GetAllBalances(after, owner).String())
			checkConversionReturns(t, app, before, after, sender, map[string]sdk.Coins{owner.String(): direct}, []string{denom})
		}
	})
}
