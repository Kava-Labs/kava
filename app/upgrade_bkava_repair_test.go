package app

import (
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
	router "github.com/kava-labs/kava/x/router/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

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
		repair := bkavaRepairHandler(app)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
		noRepair := func() {
			t.Helper()
			cache, _ := ctx.CacheContext()
			before, err := readBKAVACustody(app, cache)
			require.NoError(t, err)
			_, err = repair(cache, upgrade.Plan{}, versions)
			require.NoError(t, err)
			after, err := readBKAVACustody(app, cache)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.Equal(t, app.accountKeeper.GetAccount(ctx, backer), app.accountKeeper.GetAccount(cache, backer))
			require.Empty(t, cache.EventManager().Events())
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
			{"bkava-" + strings.ToUpper(f.alice.validator.String()), "missing Liquid delegation"},
		} {
			cache, _ := ctx.CacheContext()
			coins := sdk.NewCoins(sdk.NewInt64Coin(tc.denom, 1))
			require.NoError(t, funds.FundAccount(cache, f.bob, coins))
			_, _, err := planBKAVARepair(app, cache)
			require.ErrorContains(t, err, tc.want)
		}
		v.Tokens = sdk.ZeroInt()
		app.stakingKeeper.SetValidator(ctx, v)
		_, _, err := planBKAVARepair(app, ctx)
		require.ErrorContains(t, err, "invalid Liquid backing")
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
		repair := bkavaRepairHandler(app)
		before, err := readBKAVACustody(app, ctx)
		require.NoError(t, err)
		denoms := slices.Sorted(maps.Keys(before.byDenom))
		require.Len(t, denoms, 2)
		reject := func(c sdk.Context, reason string) {
			t.Helper()
			c, _ = c.CacheContext()
			initial, err := readBKAVACustody(app, c)
			require.NoError(t, err)
			open := app.bankKeeper.GetAllBalances(c, backer)
			_, err = repair(c, upgrade.Plan{}, versions)
			require.ErrorContains(t, err, reason)
			require.Empty(t, c.EventManager().Events())
			require.Equal(t, acc, app.accountKeeper.GetAccount(c, backer))
			require.Equal(t, open, app.bankKeeper.GetAllBalances(c, backer))
			after, err := readBKAVACustody(app, c)
			require.NoError(t, err)
			require.Equal(t, initial, after)
			require.Equal(t, app.distrKeeper.GetFeePool(ctx), app.distrKeeper.GetFeePool(c))
		}
		reject(ctx, "available 1999999ukava")
		require.NoError(t, funds.FundModuleAccount(ctx, liquid.ModuleName, sdk.NewCoins(ukava(1))))
		over, _ := ctx.CacheContext()
		require.NoError(t, funds.FundAccount(over, f.bob, sdk.NewCoins(sdk.NewInt64Coin(f.denom, 1))))
		require.NoError(t, funds.FundModuleAccount(over, liquid.ModuleName, sdk.NewCoins(ukava(1))))
		reject(over, "exceeds 2 KAVA cap")

		redirected, _ := ctx.CacheContext()
		app.distrKeeper.SetDelegatorWithdrawAddr(redirected, backer, f.bob)
		reject(redirected, "unexpected Liquid reward recipient")

		// Break only the second distribution hook, after the first debit.
		broken, _ := ctx.CacheContext()
		second, err := liquid.ParseLiquidStakingTokenDenom(denoms[1])
		require.NoError(t, err)
		app.distrKeeper.DeleteDelegatorStartingInfo(broken, second, backer)
		reject(broken, "repair "+denoms[1])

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
		updated, err := repair(after, upgrade.Plan{}, versions)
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
		for _, e := range after.EventManager().Events() {
			if e.Type == repairEvent {
				attr, ok := e.GetAttribute("denom")
				require.True(t, ok)
				repaired = append(repaired, attr.Value)
			}
		}
		require.Equal(t, denoms, repaired)
		actual, err := readBKAVACustody(app, after)
		require.NoError(t, err)
		for _, row := range before.byDenom {
			row.delegated = sdk.NewDec(26_000_000)
		}
		require.Equal(t, before, actual)
		checkRepairInvariants(t, app, after)
		retry, _ := after.CacheContext()
		_, err = repair(retry, upgrade.Plan{}, updated)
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
				owner := app.accountKeeper.GetModuleAddress(earn.ModuleName)
				app.savingsKeeper.SetDeposit(c, savings.NewDeposit(owner, coins))
				before, err := readBKAVACustody(app, c)
				require.NoError(t, err)
				require.Equal(t, sdk.MustNewDecFromStr("3.333333333333333333"), before.byDenom[denom].delegated)
				_, err = bkavaRepairHandler(app)(c, upgrade.Plan{}, app.upgradeKeeper.GetModuleVersionMap(c))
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
	for _, first := range []string{"wallet", "router"} {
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

				app.upgradeKeeper.SetUpgradeHandler(plan.Name, bkavaRepairHandler(app))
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
					sdk.NewAttribute("denom", f.denom), sdk.NewAttribute("supply", "25000000"),
					sdk.NewAttribute("before", sdk.NewDec(24_000_000).String()), sdk.NewAttribute("cost", "1000000"),
					sdk.NewAttribute("issued", sdk.NewDec(1_000_000).String()),
					sdk.NewAttribute("after", sdk.NewDec(25_000_000).String()),
					sdk.NewAttribute("excess", sdk.ZeroDec().String()),
				)
				require.Equal(t, sdk.MarkEventsToIndex([]abci.Event{abci.Event(want)}, nil), receipts)
				commit(app)
				ctx = app.NewContext(true, header)
				require.Equal(t, plan.Height, app.upgradeKeeper.GetDoneHeight(ctx, plan.Name))
				require.Equal(t, account, app.accountKeeper.GetAccount(ctx, f.alice.addr))
				f.check(t, app, ctx, bkavaPosition{wallet: 6, savings: 4, earn: 10})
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
				f.check(t, app, ctx, bkavaPosition{wallet: 6, savings: 4, earn: 10})

				beforeMaturity := app.bankKeeper.GetBalance(ctx, bob.addr, "ukava").Sub(bob.fee)
				wallet := func() {
					withdraw := savings.NewMsgWithdraw(alice.addr, sdk.NewCoins(f.coin(4)))
					a := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(6))
					b := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(4))
					alice.deliver(t, app, ctx, &a, &withdraw, &b,
						router.NewMsgWithdrawBurn(alice.addr, alice.validator, ukava(8_000_000)))
				}
				unbond := func() {
					bob.deliver(t, app, ctx, router.NewMsgWithdrawBurnUndelegate(bob.addr, bob.validator, ukava(4_000_000)))
				}
				if first == "wallet" {
					wallet()
					unbond()
				} else {
					unbond()
					wallet()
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
				app.upgradeKeeper.SetUpgradeHandler(t.Name(), bkavaRepairHandler(app))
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
