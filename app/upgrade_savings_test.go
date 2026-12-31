package app

import (
	"maps"
	"math/big"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	dist "github.com/cosmos/cosmos-sdk/x/distribution/types"
	legacygov "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	bep3 "github.com/kava-labs/kava/x/bep3/types"
	committee "github.com/kava-labs/kava/x/committee/types"
	community "github.com/kava-labs/kava/x/community/types"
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

// Alice receives ukava from Swap, direct Savings and Earn. She also holds
// locked ukava, bKAVA and a HARD claim. The second validator's
// bKAVA has no active vault and releases its backing to Community.
func TestV029SavingsSettlement(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	run := newProtocolAppRunner(t, genesis.ChainID, config)
	var header tmproto.Header
	var votes []abci.VoteInfo
	var plan upgrade.Plan
	var f bkavaFixture
	var residualVal sdk.ValAddress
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
		require.Empty(t, inv.unmatched)
		require.Empty(t, inv.bank)
		denom := app.liquidKeeper.GetLiquidStakingTokenDenom(residualVal)
		require.True(t, app.bankKeeper.GetSupply(ctx, denom).IsZero())
		pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
		queued, ok := app.stakingKeeper.GetUnbondingDelegation(ctx, pool, residualVal)
		require.True(t, ok)
		require.Len(t, queued.Entries, 1)
		require.Equal(t, sdk.NewInt(1_000_000), queued.Entries[0].Balance)
		require.Empty(t, inv.direct)
		require.Len(t, inv.vaults, 1)
		stored, found := app.hardKeeper.GetDeposit(ctx, lent.Depositor)
		require.True(t, found)
		require.Equal(t, lent, stored)
		queries := savingskeeper.NewQueryServerImpl(app.savingsKeeper)
		deposits, err := queries.Deposits(sdk.WrapSDKContext(ctx), &savings.QueryDepositsRequest{})
		require.NoError(t, err)
		require.Empty(t, deposits.Deposits)
		supply, err := queries.TotalSupply(sdk.WrapSDKContext(ctx), &savings.QueryTotalSupplyRequest{})
		require.NoError(t, err)
		require.Empty(t, supply.Result)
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
		residualVal = other.GetOperator()
		residual := sdk.NewCoins(sdk.NewInt64Coin(app.liquidKeeper.GetLiquidStakingTokenDenom(residualVal), 1_000_000))
		require.NoError(t, funds.FundModuleAccount(ctx, savings.ModuleName, residual))
		addr := app.accountKeeper.GetModuleAddress(earn.ModuleName)
		require.NoError(t, funds.FundModuleAccount(ctx, savings.ModuleName, sdk.NewCoins(ukava(300_000))))
		app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(f.alice.addr, sdk.NewCoins(f.coin(4), ukava(100_000))))
		app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(addr, residual.Add(f.coin(15), ukava(200_000))))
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

		committeeID, id := openSavingsVote(t, app, ctx, f)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[swap.ModuleName], versions[committee.ModuleName] = 1, 5
		versions[savings.ModuleName], versions[kavadist.ModuleName] = 1, 1
		ctx.KVStore(app.keys[params.StoreKey]).Set([]byte("savings/SupportedDenoms"), []byte(`["bkava","ukava"]`))
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		plan = upgrade.Plan{Name: t.Name(), Height: header.Height + 1}

		checkSavingsVersions(t, app, ctx, funding)

		// A late migration failure rolls back both sets of payouts and
		// the prior committee closure, including their events.
		retry, _ := ctx.CacheContext()
		account := app.accountKeeper.GetModuleAccount(retry, kavadist.KavaDistMacc)
		app.accountKeeper.RemoveAccount(retry, account)
		opening := mustReadSwapCustody(t, app, retry)
		vaultsUnchanged := expectVaultsUnchanged(t, app, retry)
		_, err = app.runV029Upgrade(retry, versions, funding)
		require.ErrorContains(t, err, "missing or invalid kavadist module account")
		require.Empty(t, retry.EventManager().Events())
		require.Equal(t, opening, mustReadSwapCustody(t, app, retry))
		vaultsUnchanged(retry)
		require.Equal(t, app.bankKeeper.GetAllBalances(ctx, f.alice.addr), app.bankKeeper.GetAllBalances(retry, f.alice.addr))
		require.Empty(t, app.bankKeeper.GetAllBalances(retry, lp))
		require.Len(t, app.committeeKeeper.GetProposalsByCommittee(retry, committeeID), 1)
		_, ok = app.committeeKeeper.GetVote(retry, id, f.alice.addr)
		require.True(t, ok)
		app.accountKeeper.SetModuleAccount(retry, account)
		// Repeat on the same cache with insufficient funding for the
		// repair. Every store must still match the original opening state.
		short := funding
		short.rewardsUKava--
		_, err = app.runV029Upgrade(retry, versions, short)
		require.ErrorContains(t, err, "verified Liquid rewards")
		require.Empty(t, retry.EventManager().Events())
		requireSameStores(t, app, ctx, retry)

		clean, _ := ctx.CacheContext()
		want, err := app.runV029Upgrade(clean, versions, funding)
		require.NoError(t, err)
		got, err := app.runV029Upgrade(retry, versions, funding)
		require.NoError(t, err)
		require.Equal(t, want, got)
		require.Equal(t, clean.EventManager().Events(), retry.EventManager().Events())
		requireSameStores(t, app, clean, retry)

		registerFundedUpgrade(app, plan.Name, funding)
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		header.Height++
		header.Time = header.Time.Add(6 * time.Second)
		result := app.BeginBlock(abci.RequestBeginBlock{Header: header, LastCommitInfo: abci.CommitInfo{Votes: votes}})
		swapStart, swapped := pools.checkEvents(t, result.Events, true)
		savingsStart, paid, burn := saved.checkEvents(t, result.Events, true)
		require.GreaterOrEqual(t, burn, savingsStart+len(paid))
		require.Equal(t, swapStart+len(swapped), savingsStart)
		// Four Bank sends, four positions (including the zero), two vaults and one direct deposit.
		require.Len(t, paid, 4*4+4+2+1)
		checkSavingsOrder(t, app, result.Events, id, f.coin(6))
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		check(app, app.NewContext(true, header))
	})

	run(func(app *App) {
		registerFundedUpgrade(app, plan.Name, funding)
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
		again, err := app.runV029Upgrade(repeat, versions, funding)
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

func openSavingsVote(t *testing.T, app *App, ctx sdk.Context, f bkavaFixture) (uint64, uint64) {
	t.Helper()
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
	return token.ID, id
}

func requireSameStores(t *testing.T, app *App, a, b sdk.Context) {
	t.Helper()
	for name, key := range app.keys {
		left, right := sdk.DiffKVStores(a.KVStore(key), b.KVStore(key), nil)
		require.Empty(t, left, name)
		require.Empty(t, right, name)
	}
}

func checkSavingsVersions(t *testing.T, app *App, ctx sdk.Context, funding liquidRewardFunding) {
	t.Helper()
	versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
	for _, name := range []string{bep3.ModuleName, committee.ModuleName, swap.ModuleName,
		earn.ModuleName, savings.ModuleName, hard.ModuleName, liquid.ModuleName,
		community.ModuleName, auth.ModuleName, bank.ModuleName, staking.ModuleName, dist.ModuleName} {
		trial, _ := ctx.CacheContext()
		invalid := maps.Clone(versions)
		delete(invalid, name)
		_, err := app.runV029Upgrade(trial, invalid, funding)
		require.ErrorContains(t, err, "consensus version 0", name)
		invalid[name] = 0
		_, err = app.runV029Upgrade(trial, invalid, funding)
		require.ErrorContains(t, err, "consensus version 0", name)
		invalid[name] = app.mm.GetVersionMap()[name] + 1
		_, err = app.runV029Upgrade(trial, invalid, funding)
		require.ErrorContains(t, err, "consensus version", name)
		require.Empty(t, trial.EventManager().Events())
		requireSameStores(t, app, ctx, trial)
	}
}

func checkOpeningTally(t *testing.T, app *App, ev abci.Event, id uint64, weight sdk.Coin) {
	t.Helper()
	attr, ok := sdk.Event(ev).GetAttribute(committee.AttributeKeyProposalTally)
	require.True(t, ok)
	var tally committee.QueryTallyResponse
	require.NoError(t, app.appCodec.UnmarshalJSON([]byte(attr.Value), &tally))
	require.Equal(t, id, tally.ProposalID)
	require.Equal(t, sdk.NewDecFromInt(weight.Amount), tally.YesVotes)
}

// The vote counts only the opening wallet balance, before either return.
func checkSavingsOrder(t *testing.T, app *App, block []abci.Event, id uint64, weight sdk.Coin) {
	t.Helper()
	var events []string
	for _, ev := range block {
		switch ev.Type {
		case committee.EventTypeProposalClose:
			checkOpeningTally(t, app, ev, id, weight)
			events = append(events, ev.Type)
		case swapsettlement.EventPositionSettled:
			require.NotEmpty(t, events)
			require.Equal(t, committee.EventTypeProposalClose, events[0])
		case swapsettlement.EventPoolSettled,
			settlement.EventPositionSettled, settlement.EventVaultSettled, settlement.EventDepositSettled,
			repairEvent, repairSummaryEvent, savingsBKAVARetired:
			events = append(events, ev.Type)
		}
	}
	require.Equal(t, []string{
		committee.EventTypeProposalClose,
		swapsettlement.EventPoolSettled, swapsettlement.EventPoolSettled,
		swapsettlement.EventPoolSettled, swapsettlement.EventPoolSettled,
		settlement.EventPositionSettled, settlement.EventPositionSettled, settlement.EventPositionSettled,
		settlement.EventVaultSettled, settlement.EventPositionSettled, settlement.EventVaultSettled,
		settlement.EventDepositSettled, repairEvent, repairSummaryEvent, savingsBKAVARetired,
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
			require.NoError(t, app.savingsSettlement().Settle(after))
			require.Equal(t, retained.String(), app.bankKeeper.GetAllBalances(after, sender).String())
			require.Equal(t, direct.String(), app.bankKeeper.GetAllBalances(after, owner).String())
			checkConversionReturns(t, app, before, after, sender, map[string]sdk.Coins{owner.String(): direct}, []string{denom})
		}
	})
}

// Swap and the Savings parameter migration have already run. Between plan
// scheduling and the final commit, Alice partially exits Earn and closes
// her direct deposit. Bob adds a direct deposit and one ukava is left in
// Earn's deposit without any vault shares. A final legacy HARD withdrawal
// can also leave a deposit with neither a vault nor shares.
func TestV029SavingsAtCutoff(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	run := newProtocolAppRunner(t, genesis.ChainID, config)
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f := seedBKAVA(t, app, ctx, config.TxConfig)
		plan := upgrade.Plan{Name: t.Name(), Height: header.Height + 1}
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		require.Equal(t, uint64(2), versions[swap.ModuleName])
		require.Equal(t, uint64(2), versions[savings.ModuleName])
		versions[committee.ModuleName] = 5
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		_, id := openSavingsVote(t, app, ctx, f)
		direct := savings.NewMsgWithdraw(f.alice.addr, sdk.NewCoins(f.coin(4)))
		f.alice.deliver(t, app, ctx, &direct,
			earn.NewMsgWithdraw(f.alice.addr.String(), f.coin(5), earn.STRATEGY_TYPE_SAVINGS))

		// Seed the legacy deposits directly since new entries are disabled.
		require.NoError(t, app.bankKeeper.SendCoinsFromAccountToModule(
			ctx, f.bob, savings.ModuleName, sdk.NewCoins(ukava(101))))
		app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(f.bob, sdk.NewCoins(ukava(100))))
		depositor := app.accountKeeper.GetModuleAddress(earn.ModuleName)
		app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(depositor, sdk.NewCoins(f.coin(10), ukava(1))))
		funds := TestApp{App: *app}
		require.NoError(t, funds.FundModuleAccount(ctx, earn.ModuleName, sdk.NewCoins(usdx(2))))
		require.NoError(t, app.hardKeeper.Deposit(ctx, depositor, sdk.NewCoins(usdx(2))))
		lent, found := app.hardKeeper.GetDeposit(ctx, depositor)
		require.True(t, found)
		opening := mustReadEarnCustody(t, app, ctx)
		saved := expectedSavingsReturns(app, ctx, opening)
		require.Equal(t, sdk.NewCoins(f.coin(5)), saved.wallets[string(f.alice.addr)])
		require.Equal(t, sdk.NewCoins(f.coin(5), ukava(100)), saved.wallets[string(f.bob)])
		checkWallets := expectWalletReturns(t, app, ctx, swapReturns{}, saved)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()

		registerRehearsalUpgrade(app, plan.Name)
		header.Height++
		header.Time = header.Time.Add(6 * time.Second)
		result := app.BeginBlock(abci.RequestBeginBlock{Header: header, LastCommitInfo: abci.CommitInfo{Votes: votes}})
		saved.checkEvents(t, result.Events, true)
		var closed int
		for _, event := range result.Events {
			if event.Type == committee.EventTypeProposalClose {
				checkOpeningTally(t, app, event, id, f.coin(15))
				closed++
			}
		}
		require.Equal(t, 1, closed)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		ctx = app.NewContext(true, header)
		checkWallets(app, ctx)
		require.Empty(t, app.savingsKeeper.GetAllDeposits(ctx))
		require.Empty(t, app.savingsKeeper.GetSavingsModuleAccountBalances(ctx))
		remaining, found := app.hardKeeper.GetDeposit(ctx, depositor)
		require.True(t, found)
		require.Equal(t, lent, remaining)
		require.Empty(t, mustReadEarnCustody(t, app, ctx).vaults)
		require.Equal(t, f.coin(20), app.bankKeeper.GetBalance(ctx, f.alice.addr, f.denom))
		require.Equal(t, f.coin(5), app.bankKeeper.GetBalance(ctx, f.bob, f.denom))
		f.checkVotingPower(t, app, ctx, 20)
		checkSavingsInvariants(t, app, ctx)
	})
}
