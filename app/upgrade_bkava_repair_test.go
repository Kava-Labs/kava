package app

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	bankkeeper "github.com/cosmos/cosmos-sdk/x/bank/keeper"
	distrkeeper "github.com/cosmos/cosmos-sdk/x/distribution/keeper"
	dist "github.com/cosmos/cosmos-sdk/x/distribution/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

func repairFunding(ctx sdk.Context, rewards int64) liquidRewardFunding {
	return liquidRewardFunding{
		chainID: ctx.ChainID(), height: ctx.BlockHeight() - 1,
		balanceUKava: rewards, rewardsUKava: rewards,
	}
}

func checkRepairInvariants(t *testing.T, app *App, ctx sdk.Context) {
	t.Helper()
	for _, invariant := range []sdk.Invariant{
		bankkeeper.TotalSupply(app.bankKeeper), bankkeeper.NonnegativeBalanceInvariant(app.bankKeeper),
		stakingkeeper.AllInvariants(app.stakingKeeper), distrkeeper.AllInvariants(app.distrKeeper),
	} {
		cache, _ := ctx.CacheContext()
		msg, broken := invariant(cache)
		require.False(t, broken, msg)
	}
}

func TestBKAVARepairPreflight(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
		noRepair := func() {
			t.Helper()
			cache, _ := ctx.CacheContext()
			before, err := readBKAVACustody(app, cache)
			require.NoError(t, err)
			_, err = app.runV029Upgrade(cache, versions, liquidRewardFunding{})
			require.NoError(t, err)
			after, err := readBKAVACustody(app, cache)
			require.NoError(t, err)
			require.Equal(t, before.afterSavings(), after)
			require.Equal(t, app.accountKeeper.GetAccount(ctx, backer), app.accountKeeper.GetAccount(cache, backer))
			want := expectedSavingsReturns(app, ctx, mustReadEarnCustody(t, app, ctx))
			require.Len(t, cache.EventManager().Events(), len(want.events))
			for i, e := range want.events {
				require.Equal(t, e, cache.EventManager().Events()[i])
			}
		}
		noRepair()
		f := seedBKAVA(t, app, ctx, config.TxConfig)
		noRepair()

		v, ok := app.stakingKeeper.GetValidator(ctx, f.alice.validator)
		require.True(t, ok)
		other, ok := app.stakingKeeper.GetValidatorByConsAddr(ctx, votes[1].Validator.Address)
		require.True(t, ok)
		funds := TestApp{App: *app}
		for _, tc := range []struct{ denom, want string }{
			{app.liquidKeeper.GetLiquidStakingTokenDenom(sdk.ValAddress(f.bob)), "invalid validator"},
			{app.liquidKeeper.GetLiquidStakingTokenDenom(other.GetOperator()), "missing Liquid delegation"},
			{"bkava-" + strings.ToUpper(f.alice.validator.String()), "invalid bKAVA denomination"},
			{"bkava-invalid", "invalid bKAVA denomination"},
		} {
			cache, _ := ctx.CacheContext()
			coins := sdk.NewCoins(sdk.NewInt64Coin(tc.denom, 1))
			require.NoError(t, funds.FundAccount(cache, f.bob, coins))
			_, err := app.runV029Upgrade(cache, versions, liquidRewardFunding{})
			require.ErrorContains(t, err, tc.want)
		}
		invalid, _ := ctx.CacheContext()
		v.Status = staking.Unspecified
		app.stakingKeeper.SetValidator(invalid, v)
		_, err := app.runV029Upgrade(invalid, versions, liquidRewardFunding{})
		require.ErrorContains(t, err, "invalid validator")
		v.Status = staking.Bonded
		v.Tokens = sdk.ZeroInt()
		app.stakingKeeper.SetValidator(ctx, v)
		_, err = app.runV029Upgrade(ctx, versions, liquidRewardFunding{})
		require.ErrorContains(t, err, "invalid Liquid backing")
	})
}

func TestBKAVARepairCap(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		f := seedBKAVA(t, app, ctx, config.TxConfig)
		funds := TestApp{App: *app}
		backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
		for _, cost := range []int64{1_999_999, 2_000_000, 2_000_001, 4_999_999, 5_000_000, 5_000_001} {
			t.Run(fmt.Sprint(cost), func(t *testing.T) {
				c, _ := ctx.CacheContext()
				require.NoError(t, funds.FundAccount(c, f.bob, sdk.NewCoins(sdk.NewInt64Coin(f.denom, cost))))
				require.NoError(t, funds.FundModuleAccount(c, liquid.ModuleName, sdk.NewCoins(ukava(cost))))
				// Two KAVA is an off-chain warning only.
				_, err := app.runV029Upgrade(c, versions, repairFunding(c, cost))
				if cost > 5_000_000 {
					require.ErrorContains(t, err, "exceeds 5 KAVA cap")
					require.Equal(t, ukava(cost), app.bankKeeper.GetBalance(c, backer, "ukava"))
					return
				}
				require.NoError(t, err)
				require.Equal(t, ukava(0), app.bankKeeper.GetBalance(c, backer, "ukava"))
				checkRepairInvariants(t, app, c)
			})
		}
	})
}

// Two validators each lack one million shares. Both have accrued rewards,
// but the entire two KAVA must be available before the first delegation.
func TestBKAVARepairBudgetAndRollback(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f := seedBKAVA(t, app, ctx, config.TxConfig)
		backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
		funds := TestApp{App: *app}
		other, ok := app.stakingKeeper.GetValidatorByConsAddr(ctx, votes[1].Validator.Address)
		require.True(t, ok)
		seedLiquidDelegation(t, app, ctx, other, 25_000_000)
		denom := app.liquidKeeper.GetLiquidStakingTokenDenom(other.GetOperator())
		extra := sdk.NewCoins(f.coin(1), sdk.NewInt64Coin(denom, 26_000_000))
		require.NoError(t, funds.FundAccount(ctx, f.bob, extra))
		require.NoError(t, funds.FundModuleAccount(ctx, liquid.ModuleName, sdk.NewCoins(ukava(1_999_999))))
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		ctx = nextProtocolBlock(t, app, &header, votes)

		// The shared Liquid migration must roll back along with the repair.
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[liquid.ModuleName] = 1
		acc := app.accountKeeper.GetModuleAccount(ctx, liquid.ModuleName).(*auth.ModuleAccount)
		acc.Permissions = []string{auth.Minter, auth.Burner}
		app.accountKeeper.SetModuleAccount(ctx, acc)
		funding := repairFunding(ctx, 2_000_000)
		before, err := readBKAVACustody(app, ctx)
		require.NoError(t, err)
		denoms := slices.Sorted(maps.Keys(before.byDenom))
		require.Len(t, denoms, 2)
		reject := func(c sdk.Context, budget liquidRewardFunding, reason string) {
			t.Helper()
			c, _ = c.CacheContext()
			initial, err := readBKAVACustody(app, c)
			require.NoError(t, err)
			account := app.accountKeeper.GetAccount(c, backer)
			signing := app.evmKeeper.GetParams(c)
			pool := app.accountKeeper.GetModuleAddress(staking.BondedPoolName)
			bonded := app.bankKeeper.GetBalance(c, pool, "ukava")
			distribution := app.accountKeeper.GetModuleAddress(dist.ModuleName)
			rewards := app.bankKeeper.GetBalance(c, distribution, "ukava")
			open := app.bankKeeper.GetAllBalances(c, backer)
			_, err = app.runV029Upgrade(c, versions, budget)
			require.ErrorContains(t, err, reason)
			require.Empty(t, c.EventManager().Events())
			require.Equal(t, account, app.accountKeeper.GetAccount(c, backer))
			require.Equal(t, signing, app.evmKeeper.GetParams(c))
			require.Equal(t, bonded, app.bankKeeper.GetBalance(c, pool, "ukava"))
			require.Equal(t, rewards, app.bankKeeper.GetBalance(c, distribution, "ukava"))
			require.Equal(t, open, app.bankKeeper.GetAllBalances(c, backer))
			after, err := readBKAVACustody(app, c)
			require.NoError(t, err)
			require.Equal(t, initial, after)
			require.Equal(t, app.distrKeeper.GetFeePool(ctx), app.distrKeeper.GetFeePool(c))
		}
		reject(ctx, funding, "opening balance 1999999ukava below verified 2000000ukava")
		require.NoError(t, funds.FundModuleAccount(ctx, liquid.ModuleName, sdk.NewCoins(ukava(1))))
		// An ordinary send before the snapshot, or any later credit, cannot
		// supplement the verified reward portion of the opening balance.
		short := repairFunding(ctx, 1_999_999)
		reject(ctx, short, "verified Liquid rewards 1999999ukava")
		short.balanceUKava++
		reject(ctx, short, "verified Liquid rewards 1999999ukava")
		reject(ctx, liquidRewardFunding{}, "invalid Liquid reward funding")
		invalid := funding
		invalid.height = ctx.BlockHeight()
		reject(ctx, invalid, "invalid Liquid reward funding")
		invalid = funding
		invalid.chainID = "another-chain"
		reject(ctx, invalid, "invalid Liquid reward funding")
		invalid = funding
		invalid.balanceUKava--
		reject(ctx, invalid, "invalid Liquid reward funding")
		over, _ := ctx.CacheContext()
		require.NoError(t, funds.FundAccount(over, f.bob, sdk.NewCoins(sdk.NewInt64Coin(f.denom, 3_000_001))))
		require.NoError(t, funds.FundModuleAccount(over, liquid.ModuleName, sdk.NewCoins(ukava(3_000_001))))
		reject(over, repairFunding(ctx, 5_000_001), "exceeds 5 KAVA cap")

		redirected, _ := ctx.CacheContext()
		app.distrKeeper.SetDelegatorWithdrawAddr(redirected, backer, f.bob)
		reject(redirected, funding, "unexpected Liquid reward recipient")

		missing, _ := ctx.CacheContext()
		app.accountKeeper.RemoveAccount(missing, acc)
		reject(missing, funding, "missing Liquid account")

		wrongBond, _ := ctx.CacheContext()
		params := app.stakingKeeper.GetParams(wrongBond)
		params.BondDenom = "other"
		require.NoError(t, app.stakingKeeper.SetParams(wrongBond, params))
		reject(wrongBond, funding, "requires a ukava staking pool")

		// Break only the second distribution hook, after the first debit.
		broken, _ := ctx.CacheContext()
		second, err := liquid.ParseLiquidStakingTokenDenom(denoms[1])
		require.NoError(t, err)
		app.distrKeeper.DeleteDelegatorStartingInfo(broken, second, backer)
		reject(broken, funding, "repair "+denoms[1])

		// Five ukava of ordinary sends are already in the verified balance
		// and two more arrive later. All seven must remain after the repair.
		funding.balanceUKava += 5
		require.NoError(t, funds.FundModuleAccount(ctx, liquid.ModuleName, sdk.NewCoins(ukava(7))))

		// Price the rewards independently with ordinary SDK withdrawals.
		ref, _ := ctx.CacheContext()
		for _, name := range denoms {
			val, err := liquid.ParseLiquidStakingTokenDenom(name)
			require.NoError(t, err)
			rewards, err := app.distrKeeper.WithdrawDelegationRewards(ref, backer, val)
			require.NoError(t, err)
			require.True(t, rewards.AmountOf("ukava").IsPositive())
		}
		supply := app.bankKeeper.GetSupply(ctx, "ukava")
		after, _ := ctx.CacheContext()
		updated, err := app.runV029Upgrade(after, versions, funding)
		require.NoError(t, err)
		require.NoError(t, app.liquidKeeper.ValidateModuleAccount(after))
		require.Equal(t, supply, app.bankKeeper.GetSupply(after, "ukava"))
		balance := func(c sdk.Context, module string) sdk.Coin {
			return app.bankKeeper.GetBalance(c, app.accountKeeper.GetModuleAddress(module), "ukava")
		}
		require.Equal(t, balance(ref, liquid.ModuleName).Sub(ukava(2_000_000)), balance(after, liquid.ModuleName))
		require.Equal(t, balance(ref, dist.ModuleName), balance(after, dist.ModuleName))
		require.Equal(t, app.distrKeeper.GetFeePool(ref), app.distrKeeper.GetFeePool(after))
		require.Equal(t, balance(ctx, staking.BondedPoolName).Add(ukava(2_000_000)), balance(after, staking.BondedPoolName))
		var repaired []string
		var summaries []sdk.Event
		for _, e := range after.EventManager().Events() {
			if e.Type == repairEvent {
				attr, ok := e.GetAttribute("denom")
				require.True(t, ok)
				repaired = append(repaired, attr.Value)
			} else if e.Type == repairSummaryEvent {
				summaries = append(summaries, e)
			}
		}
		require.Equal(t, denoms, repaired)
		credit := balance(ref, liquid.ModuleName).Sub(ukava(2_000_007))
		require.Equal(t, []sdk.Event{sdk.NewEvent(repairSummaryEvent,
			sdk.NewAttribute("validators", "2"),
			sdk.NewAttribute("funding_height", fmt.Sprint(funding.height)),
			sdk.NewAttribute("verified_balance_ukava", "2000005"),
			sdk.NewAttribute("verified_rewards_ukava", "2000000"),
			sdk.NewAttribute("opening_ukava", "2000007"),
			sdk.NewAttribute("principal_ukava", "2000000"),
			sdk.NewAttribute("received_rewards_ukava", credit.Amount.String()),
			sdk.NewAttribute("closing_ukava", credit.Add(ukava(7)).Amount.String()),
		)}, summaries)
		actual, err := readBKAVACustody(app, after)
		require.NoError(t, err)
		for _, row := range before.byDenom {
			row.delegated = sdk.NewDec(26_000_000)
		}
		require.Equal(t, before.afterSavings(), actual)
		checkRepairInvariants(t, app, after)
		retry, _ := after.CacheContext()
		_, err = app.runV029Upgrade(retry, updated, funding)
		require.NoError(t, err)
		require.Empty(t, retry.EventManager().Events())
		require.Equal(t, balance(after, liquid.ModuleName), balance(retry, liquid.ModuleName))
	})
}

// Even an unmatched Savings deposit contributes to the outstanding supply.
// A jailed validator must stay jailed and the new tokens go to the non-bonded pool.
func TestBKAVARepairFractionalBacking(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		cons := votes[1].Validator
		sk := app.stakingKeeper
		sk.Slash(ctx, cons.Address, header.Height, cons.Power, sdk.MustNewDecFromStr("0.4"))
		val, ok := sk.GetValidatorByConsAddr(ctx, cons.Address)
		require.True(t, ok)
		seedLiquidDelegation(t, app, ctx, val, 2)
		// Surplus on the other validator cannot cover this one.
		other, ok := sk.GetValidatorByConsAddr(ctx, votes[0].Validator.Address)
		require.True(t, ok)
		seedLiquidDelegation(t, app, ctx, other, 100)
		sk.Jail(ctx, cons.Address)
		denom := app.liquidKeeper.GetLiquidStakingTokenDenom(val.GetOperator())
		funds := TestApp{App: *app}
		require.NoError(t, funds.FundModuleAccount(ctx, liquid.ModuleName, sdk.NewCoins(ukava(2))))
		for _, status := range []staking.BondStatus{staking.Unbonding, staking.Unbonded} {
			app.EndBlock(abci.RequestEndBlock{Height: header.Height})
			app.Commit()
			ctx = nextProtocolBlock(t, app, &header, votes[:1])
			current, found := sk.GetValidatorByConsAddr(ctx, cons.Address)
			require.True(t, found)
			require.Equal(t, status, current.Status)
			require.True(t, current.Jailed)
			// One additional ukava leaves exactly 10^-18 shares missing
			// for a supply of five. Rounding the quote to nearest loses it.
			for _, tc := range []struct {
				supply, cost int64
				after        string
			}{
				{4, 1, "4.999999999999999999"},
				{5, 2, "6.666666666666666666"},
			} {
				c, _ := ctx.CacheContext()
				coins := sdk.NewCoins(sdk.NewInt64Coin(denom, tc.supply))
				require.NoError(t, funds.FundModuleAccount(c, savings.ModuleName, coins))
				owner := app.accountKeeper.GetModuleAccount(c, earn.ModuleName).GetAddress()
				app.savingsKeeper.SetDeposit(c, savings.NewDeposit(owner, coins))
				before, err := readBKAVACustody(app, c)
				require.NoError(t, err)
				require.Equal(t, sdk.MustNewDecFromStr("3.333333333333333333"), before.byDenom[denom].delegated)
				_, err = app.runV029Upgrade(c, app.upgradeKeeper.GetModuleVersionMap(c), repairFunding(c, 2))
				require.NoError(t, err)
				after, err := readBKAVACustody(app, c)
				require.NoError(t, err)
				before.byDenom[denom].delegated = sdk.MustNewDecFromStr(tc.after)
				require.Equal(t, before, after)
				repaired, found := sk.GetValidatorByConsAddr(c, cons.Address)
				require.True(t, found)
				expected, _ := current.AddTokensFromDel(sdk.NewInt(tc.cost))
				require.Equal(t, expected, repaired)
				key := staking.GetValidatorsByPowerIndexKey(repaired, sk.PowerReduction(c))
				require.False(t, c.KVStore(app.keys[staking.StoreKey]).Has(key))
				pool := app.accountKeeper.GetModuleAddress(staking.NotBondedPoolName)
				require.Equal(t, app.bankKeeper.GetBalance(ctx, pool, "ukava").Add(ukava(tc.cost)),
					app.bankKeeper.GetBalance(c, pool, "ukava"))
				checkRepairInvariants(t, app, c)
			}
			if status == staking.Unbonding {
				// EndBlock moves mature validators off the unbonding queue.
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
				header.Time = header.Time.Add(sk.UnbondingTime(ctx))
				nextProtocolBlock(t, app, &header, votes[:1])
			}
		}
	})
}

// Exhaust a repaired validator in either order. A later slash reduces the
// value of every share, including the new ones, without reopening the gap.
func TestBKAVARepairUpgrade(t *testing.T) {
	for _, first := range []string{"alice", "bob"} {
		t.Run(first, func(t *testing.T) {
			genesis := internalTestnetGenesis(t)
			config := MakeEncodingConfig()
			withApp := newProtocolAppRunner(t, genesis.ChainID, config)
			var header tmproto.Header
			var votes []abci.VoteInfo
			var f bkavaFixture
			var maturity time.Time
			var atMaturity sdk.Coin
			locked := sdk.NewCoins(ukava(600_000))
			commit := func(app *App) {
				t.Helper()
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
				checkRepairInvariants(t, app, app.NewContext(true, header))
			}
			withApp(func(app *App) {
				header, votes = initInternalTestnet(t, app, genesis)
				ctx := nextProtocolBlock(t, app, &header, votes)
				f = seedBKAVAWithBacking(t, app, ctx, config.TxConfig, 24_000_000)
				funds := TestApp{App: *app}
				require.NoError(t, funds.FundModuleAccount(ctx, liquid.ModuleName, sdk.NewCoins(ukava(1_000_000))))
				base := app.accountKeeper.GetAccount(ctx, f.alice.addr)
				holder := auth.NewBaseAccount(f.alice.addr, base.GetPubKey(), base.GetAccountNumber(), base.GetSequence())
				periods := vesting.Periods{{Length: 3600, Amount: locked}}
				account := vesting.NewPeriodicVestingAccount(holder, locked, header.Time.Unix(), periods)
				app.accountKeeper.SetAccount(ctx, account)
				plan := upgrade.Plan{Name: t.Name(), Height: header.Height + 1}
				require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
				commit(app)

				registerFundedUpgrade(app, plan.Name, repairFunding(ctx, 1_000_000))
				header.Height++
				header.Time = header.Time.Add(6 * time.Second)
				events := app.BeginBlock(abci.RequestBeginBlock{
					Header: header, LastCommitInfo: abci.CommitInfo{Votes: votes},
				}).Events
				var receipts []abci.Event
				for _, e := range events {
					if e.Type == repairEvent {
						receipts = append(receipts, e)
					}
				}
				want := sdk.NewEvent(repairEvent,
					sdk.NewAttribute("validator", f.alice.validator.String()),
					sdk.NewAttribute("denom", f.denom),
					sdk.NewAttribute("funder", app.accountKeeper.GetModuleAddress(liquid.ModuleName).String()),
					sdk.NewAttribute("supply", "25000000"),
					sdk.NewAttribute("shares_before", sdk.NewDec(24_000_000).String()),
					sdk.NewAttribute("principal_ukava", "1000000"),
					sdk.NewAttribute("pool", staking.BondedPoolName),
					sdk.NewAttribute("shares_issued", sdk.NewDec(1_000_000).String()),
					sdk.NewAttribute("shares_after", sdk.NewDec(25_000_000).String()),
					sdk.NewAttribute("excess_shares", sdk.ZeroDec().String()),
				)
				require.Equal(t, sdk.MarkEventsToIndex([]abci.Event{abci.Event(want)}, nil), receipts)
				commit(app)
				ctx = app.NewContext(true, header)
				require.Equal(t, plan.Height, app.upgradeKeeper.GetDoneHeight(ctx, plan.Name))
				require.Equal(t, account, app.accountKeeper.GetAccount(ctx, f.alice.addr))
				f.checkReturned(t, app, ctx)
			})

			withApp(func(app *App) {
				calls := registerRehearsalUpgrade(app, t.Name())
				ctx := nextProtocolBlock(t, app, &header, votes)
				require.Zero(t, *calls)
				alice := f.alice
				bob := protocolUser{addr: f.bob, key: secp256k1.GenPrivKeyFromSecret([]byte("Bob")),
					txConfig: config.TxConfig, validator: alice.validator, fee: alice.fee}
				sk := app.stakingKeeper
				v, ok := sk.GetValidator(ctx, alice.validator)
				require.True(t, ok)
				power := sk.TokensToConsensusPower(ctx, v.Tokens)
				sk.Slash(ctx, header.ProposerAddress, header.Height, power, sdk.MustNewDecFromStr("0.2"))
				f.ukavaPerBKAVA = 800_000
				f.checkReturned(t, app, ctx)

				beforeMaturity := app.bankKeeper.GetBalance(ctx, bob.addr, "ukava").Sub(bob.fee)
				stake := func() {
					a := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(6))
					b := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(4))
					c := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(10))
					alice.deliver(t, app, ctx, &a, &b, &c)
				}
				unbond := func() {
					msg := liquid.NewMsgBurnUndelegate(bob.addr, bob.validator, f.coin(5))
					bob.deliver(t, app, ctx, &msg)
				}
				if first == "alice" {
					stake()
					unbond()
				} else {
					unbond()
					stake()
				}
				inv, err := readBKAVACustody(app, ctx)
				require.NoError(t, err)
				require.NotContains(t, inv.byDenom, f.denom)
				_, found := sk.GetDelegation(ctx, app.accountKeeper.GetModuleAddress(liquid.ModuleName), alice.validator)
				require.False(t, found)
				d, found := sk.GetDelegation(ctx, alice.addr, alice.validator)
				require.True(t, found)
				require.Equal(t, sdk.NewDec(20_000_000), d.Shares)
				acc := app.accountKeeper.GetAccount(ctx, alice.addr).(*vesting.PeriodicVestingAccount)
				require.Equal(t, locked, acc.DelegatedVesting)
				require.Equal(t, sdk.NewCoins(ukava(15_400_000)), acc.DelegatedFree)
				pending, found := sk.GetUnbondingDelegation(ctx, bob.addr, bob.validator)
				require.True(t, found)
				require.Len(t, pending.Entries, 1)
				require.Equal(t, sdk.NewInt(4_000_000), pending.Entries[0].Balance)
				maturity = header.Time.Add(sk.UnbondingTime(ctx))
				require.Equal(t, maturity, pending.Entries[0].CompletionTime)
				require.Equal(t, beforeMaturity, app.bankKeeper.GetBalance(ctx, bob.addr, "ukava"))
				atMaturity = beforeMaturity.Add(ukava(4_000_000))
				commit(app)
			})
			withApp(func(app *App) {
				registerRehearsalUpgrade(app, t.Name())
				for _, offset := range []time.Duration{-time.Second, 0, time.Second} {
					header.Time = maturity.Add(offset - 6*time.Second)
					nextProtocolBlock(t, app, &header, votes)
					commit(app)
					ctx := app.NewContext(true, header)
					_, pending := app.stakingKeeper.GetUnbondingDelegation(ctx, f.bob, f.alice.validator)
					require.Equal(t, offset < 0, pending)
					want := atMaturity
					if offset < 0 {
						want = want.Sub(ukava(4_000_000))
					}
					require.Equal(t, want, app.bankKeeper.GetBalance(ctx, f.bob, "ukava"))
				}
			})
		})
	}
}
