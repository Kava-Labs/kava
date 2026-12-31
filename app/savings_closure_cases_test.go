package app

import (
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	community "github.com/kava-labs/kava/x/community/types"
	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

func addSavingsResidual(t *testing.T, app *App, ctx sdk.Context, coins sdk.Coins) {
	t.Helper()
	owner := app.accountKeeper.GetModuleAccount(ctx, earn.ModuleName).GetAddress()
	d, _ := app.savingsKeeper.GetDeposit(ctx, owner)
	require.NoError(t, (TestApp{App: *app}).FundModuleAccount(ctx, savings.ModuleName, coins))
	app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(owner, d.Amount.Add(coins...)))
}

// Three ukava buy 3.75 shares after a 20% slash. The user claim on the
// same validator is independent of Earn's deposit with no surviving shares.
func TestV029SavingsClosure(t *testing.T) {
	g := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	run := newProtocolAppRunner(t, g.ChainID, config)
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, g)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f := seedBKAVA(t, app, ctx, config.TxConfig)
		funds := TestApp{App: *app}
		sk := app.stakingKeeper
		cons := votes[1].Validator
		sk.Slash(ctx, cons.Address, ctx.BlockHeight(), cons.Power, sdk.MustNewDecFromStr("0.2"))
		v, found := sk.GetValidatorByConsAddr(ctx, cons.Address)
		require.True(t, found)
		seedLiquidDelegation(t, app, ctx, v, 3)
		val := v.GetOperator()
		denom := app.liquidKeeper.GetLiquidStakingTokenDenom(val)
		coin := func(n int64) sdk.Coin { return sdk.NewInt64Coin(denom, n) }
		address := app.accountKeeper.GetModuleAddress
		pool, backer := address(community.ModuleName), address(liquid.ModuleName)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		require.NoError(t, funds.FundModuleAccount(ctx, liquid.ModuleName, sdk.NewCoins(ukava(1))))
		open := app.bankKeeper.GetAllBalances(ctx, pool)
		for _, tc := range []struct {
			name                                  string
			burn, direct, wallet, pending, repair int64 // negative pending means no shares available
			left                                  string
		}{
			{"entire supply", 5, 0, 0, 3, 0, "0"},
			{"surplus", 2, 0, 0, 1, 0, "1.75"},
			{"zero credit", 1, 0, 0, 0, 0, "2.75"},
			{"wallet dust", 5, 0, 1, 2, 0, "1"},
			{"wallet exit", 5, 0, 2, 1, 0, "2"},
			{"shared", 5, 2, 0, 1, 0, "2"},
			{"fraction remaining", 5, 3, 0, 0, 0, "3"},
			{"repair user only", 5, 4, 0, -1, 1, "5"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, _ := ctx.CacheContext()
				addSavingsResidual(t, app, c, sdk.NewCoins(coin(tc.burn), ukava(7)))
				if tc.direct > 0 {
					coins := sdk.NewCoins(coin(tc.direct))
					require.NoError(t, funds.FundModuleAccount(c, savings.ModuleName, coins))
					app.savingsKeeper.SetDeposit(c, savings.NewDeposit(f.bob, coins))
				}
				if tc.wallet > 0 {
					require.NoError(t, funds.FundAccount(c, f.bob, sdk.NewCoins(coin(tc.wallet))))
				}
				wallets := expectedSavingsReturns(app, c, mustReadEarnCustody(t, app, c))
				check := expectWalletReturns(t, app, c, swapReturns{}, wallets)
				updated, err := app.rehearseSavingsClosure(c, versions, repairFunding(c, tc.repair))
				require.NoError(t, err)
				check(app, c)
				require.Empty(t, app.savingsKeeper.GetAllDeposits(c))
				require.Empty(t, app.savingsKeeper.GetSavingsModuleAccountBalances(c))
				require.Equal(t, open.Add(ukava(7)), app.bankKeeper.GetAllBalances(c, pool))
				require.Equal(t, coin(tc.direct+tc.wallet), app.bankKeeper.GetSupply(c, denom))
				require.Equal(t, coin(tc.direct+tc.wallet), app.bankKeeper.GetBalance(c, f.bob, denom))
				require.Equal(t, ukava(1-tc.repair), app.bankKeeper.GetBalance(c, backer, "ukava"))
				left := sdk.MustNewDecFromStr(tc.left)
				d, found := sk.GetDelegation(c, backer, val)
				require.Equal(t, left.IsPositive(), found)
				if found {
					require.Equal(t, left, d.Shares)
				}
				ubd, queued := sk.GetUnbondingDelegation(c, pool, val)
				require.Equal(t, tc.pending >= 0, queued)
				completion := ""
				pending := sdk.ZeroInt()
				if queued {
					require.Len(t, ubd.Entries, 1)
					completion = ubd.Entries[0].CompletionTime.UTC().Format(time.RFC3339Nano)
					pending = sdk.NewInt(tc.pending)
					require.True(t, pending.Equal(ubd.Entries[0].Balance))
				}
				released := sdk.MustNewDecFromStr("3.75").Sub(left)
				if tc.repair > 0 {
					released = sdk.ZeroDec()
				}
				receipts := sdk.Events{}
				for _, event := range c.EventManager().Events() {
					if event.Type == "savings_bkava_retired" || event.Type == "savings_residual_transferred" {
						receipts = append(receipts, event)
					}
				}
				require.Equal(t, sdk.Events{
					sdk.NewEvent("savings_residual_transferred",
						sdk.NewAttribute("sender", address(savings.ModuleName).String()),
						sdk.NewAttribute("depositor", address(earn.ModuleName).String()),
						sdk.NewAttribute("recipient", pool.String()), sdk.NewAttribute("amount", "7ukava")),
					sdk.NewEvent("savings_bkava_retired",
						sdk.NewAttribute("validator", val.String()), sdk.NewAttribute("burned", coin(tc.burn).String()),
						sdk.NewAttribute("shares", released.String()), sdk.NewAttribute("recipient", pool.String()),
						sdk.NewAttribute("pending_ukava", pending.String()), sdk.NewAttribute("completion_time", completion)),
				}, receipts)
				if tc.wallet > 0 {
					checkRemainingWallet(t, app, c, val, f.bob, coin(tc.wallet))
				}
				checkSavingsInvariants(t, app, c)
				checkRepairInvariants(t, app, c)
				again, _ := c.CacheContext()
				_, err = app.rehearseSavingsClosure(again, updated, liquidRewardFunding{})
				require.NoError(t, err)
				require.Empty(t, again.EventManager().Events())
				repeated, _ := sk.GetUnbondingDelegation(again, pool, val)
				require.Equal(t, ubd, repeated)
			})
		}
	})
}

// On this slashed validator a wallet with one unit must keep its coin.
// A wallet with two can use either exit without touching Community's entry.
func checkRemainingWallet(
	t *testing.T, app *App, ctx sdk.Context, val sdk.ValAddress, holder sdk.AccAddress, coin sdk.Coin,
) {
	t.Helper()
	stake, _ := ctx.CacheContext()
	unbond, _ := ctx.CacheContext()
	shares, stakeErr := app.liquidKeeper.BurnDerivative(stake, holder, val, coin)
	paid, _, unbondErr := app.liquidKeeper.BurnUndelegate(unbond, holder, val, coin)
	if coin.Amount.Equal(sdk.OneInt()) {
		require.ErrorIs(t, stakeErr, liquid.ErrUntransferableShares)
		require.ErrorIs(t, unbondErr, liquid.ErrUntransferableShares)
		requireSameStores(t, app, ctx, stake)
		requireSameStores(t, app, ctx, unbond)
		return
	}
	require.NoError(t, stakeErr)
	require.NoError(t, unbondErr)
	require.Equal(t, sdk.NewDec(2), shares)
	require.Equal(t, sdk.OneInt(), paid)
	pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
	before, _ := app.stakingKeeper.GetUnbondingDelegation(ctx, pool, val)
	for _, c := range []sdk.Context{stake, unbond} {
		require.True(t, app.bankKeeper.GetSupply(c, coin.Denom).IsZero())
		after, found := app.stakingKeeper.GetUnbondingDelegation(c, pool, val)
		require.True(t, found)
		require.Equal(t, before, after)
		checkRepairInvariants(t, app, c)
	}
}

func TestV029SavingsClosureMaturity(t *testing.T) {
	for _, tc := range []struct {
		name           string
		units, pending int64
		hold           bool
	}{
		{"ordinary", 1_000_000, 1_000_000, false},
		{"below one ukava", 1, 0, false},
		{"slash and hold", 1_000_000, 1_000_000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := internalTestnetGenesis(t)
			run := newProtocolAppRunner(t, g.ChainID, MakeEncodingConfig())
			var header tmproto.Header
			var votes []abci.VoteInfo
			var val sdk.ValAddress
			var pool sdk.AccAddress
			var entry staking.UnbondingDelegationEntry
			calls := 0
			register := func(app *App) {
				app.upgradeKeeper.SetUpgradeHandler(t.Name(), func(
					c sdk.Context, _ upgrade.Plan, from module.VersionMap,
				) (module.VersionMap, error) {
					calls++
					return app.rehearseSavingsClosure(c, from, liquidRewardFunding{})
				})
			}
			run(func(app *App) {
				register(app)
				header, votes = initInternalTestnet(t, app, g)
				ctx := nextProtocolBlock(t, app, &header, votes)
				sk := app.stakingKeeper
				v, ok := sk.GetValidatorByConsAddr(ctx, votes[0].Validator.Address)
				require.True(t, ok)
				val = v.GetOperator()
				pool = app.accountKeeper.GetModuleAddress(community.ModuleName)
				// Preserve the pool's own delegation while unbonding exactly
				// the backing freed by the unmatched coins.
				_, err := sk.Delegate(ctx, pool, sdk.NewInt(13), staking.Unbonded, v, true)
				require.NoError(t, err)
				v, _ = sk.GetValidator(ctx, val)
				seedLiquidDelegation(t, app, ctx, v, tc.units)
				if tc.pending == 0 {
					cons := votes[0].Validator
					sk.Slash(ctx, cons.Address, header.Height, cons.Power, sdk.MustNewDecFromStr("0.1"))
				}
				coin := sdk.NewInt64Coin(app.liquidKeeper.GetLiquidStakingTokenDenom(val), tc.units)
				addSavingsResidual(t, app, ctx, sdk.NewCoins(coin))

				plan := upgrade.Plan{Name: t.Name(), Height: header.Height + 1}
				require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
				ctx = nextProtocolBlock(t, app, &header, votes)
				require.Equal(t, plan.Height, app.upgradeKeeper.GetDoneHeight(ctx, plan.Name))
				d, found := sk.GetDelegation(ctx, pool, val)
				require.True(t, found)
				require.Equal(t, sdk.NewDec(13), d.Shares)
				ubd, found := sk.GetUnbondingDelegation(ctx, pool, val)
				require.True(t, found)
				require.Len(t, ubd.Entries, 1)
				entry = ubd.Entries[0]
				require.True(t, ctx.KVStore(app.keys[staking.StoreKey]).Has(staking.GetUnbondingIndexKey(entry.UnbondingId)))
				require.Equal(t, header.Height, entry.CreationHeight)
				require.True(t, header.Time.Add(sk.UnbondingTime(ctx)).Equal(entry.CompletionTime))
				require.True(t, entry.Balance.Equal(sdk.NewInt(tc.pending)))
				require.True(t, app.bankKeeper.GetSupply(ctx, coin.Denom).IsZero())
				_, found = sk.GetDelegation(ctx, app.accountKeeper.GetModuleAddress(liquid.ModuleName), val)
				require.False(t, found)
				checkRepairInvariants(t, app, ctx)
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
			})

			run(func(app *App) {
				register(app)
				ctx := nextProtocolBlock(t, app, &header, votes)
				sk := app.stakingKeeper
				early, err := sk.CompleteUnbonding(ctx, pool, val)
				require.NoError(t, err)
				require.Empty(t, early)
				if tc.hold {
					// A prior infraction can still slash the pending principal.
					cons := votes[0].Validator
					sk.Slash(ctx, cons.Address, entry.CreationHeight-1, cons.Power, sdk.MustNewDecFromStr("0.1"))
					ubd, ok := sk.GetUnbondingDelegationByUnbondingID(ctx, entry.UnbondingId)
					require.True(t, ok)
					require.Equal(t, sdk.NewInt(900_000), ubd.Entries[0].Balance)
					require.NoError(t, sk.PutUnbondingOnHold(ctx, entry.UnbondingId))
				}
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
				header.Time = entry.CompletionTime.Add(time.Second)
				ctx = nextProtocolBlock(t, app, &header, votes)
				before := app.bankKeeper.GetBalance(ctx, pool, "ukava")
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
				ctx = app.NewContext(true, header)
				if tc.hold {
					require.Equal(t, before, app.bankKeeper.GetBalance(ctx, pool, "ukava"))
					ctx = nextProtocolBlock(t, app, &header, votes)
					before = app.bankKeeper.GetBalance(ctx, pool, "ukava")
					require.NoError(t, sk.UnbondingCanComplete(ctx, entry.UnbondingId))
					require.Error(t, sk.UnbondingCanComplete(ctx, entry.UnbondingId))
					require.Equal(t, before.Add(ukava(900_000)), app.bankKeeper.GetBalance(ctx, pool, "ukava"))
					app.EndBlock(abci.RequestEndBlock{Height: header.Height})
					app.Commit()
				} else {
					require.Equal(t, before.Add(ukava(tc.pending)), app.bankKeeper.GetBalance(ctx, pool, "ukava"))
				}
			})
			run(func(app *App) {
				register(app)
				ctx := nextProtocolBlock(t, app, &header, votes)
				_, found := app.stakingKeeper.GetUnbondingDelegationByUnbondingID(ctx, entry.UnbondingId)
				require.False(t, found)
				require.False(t, ctx.KVStore(app.keys[staking.StoreKey]).Has(staking.GetUnbondingIndexKey(entry.UnbondingId)))
				_, found = app.stakingKeeper.GetUnbondingDelegation(ctx, pool, val)
				require.False(t, found)
				before := app.bankKeeper.GetBalance(ctx, pool, "ukava")
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
				ctx = app.NewContext(true, header)
				require.Equal(t, before, app.bankKeeper.GetBalance(ctx, pool, "ukava"))
				checkRepairInvariants(t, app, ctx)
			})
			require.Equal(t, 1, calls)
		})
	}
}

// A failure after the proposed burn must also undo ordinary wallet returns,
// earlier migrations, reward withdrawals and the new unbonding indexes.
func TestV029SavingsClosureRollback(t *testing.T) {
	g := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	run := newProtocolAppRunner(t, g.ChainID, config)
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, g)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f := seedBKAVAWithBacking(t, app, ctx, config.TxConfig, 24_000_000)
		pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
		backer := app.accountKeeper.GetModuleAddress(liquid.ModuleName)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		funding := repairFunding(ctx, 1_000_000)
		require.NoError(t, (TestApp{App: *app}).FundModuleAccount(ctx, liquid.ModuleName, sdk.NewCoins(ukava(1_000_000))))
		sk := app.stakingKeeper
		other, found := sk.GetValidatorByConsAddr(ctx, votes[1].Validator.Address)
		require.True(t, found)
		val := other.GetOperator()
		coin := sdk.NewInt64Coin(app.liquidKeeper.GetLiquidStakingTokenDenom(val), 9)
		addSavingsResidual(t, app, ctx, sdk.NewCoins(coin, ukava(6)))

		versions[savings.ModuleName] = 1
		ctx.KVStore(app.keys[params.StoreKey]).Set([]byte("savings/SupportedDenoms"), []byte(`["bkava","ukava"]`))
		reject := func(c sdk.Context, reason string) {
			t.Helper()
			trial, _ := c.CacheContext()
			_, err := app.rehearseSavingsClosure(trial, versions, funding)
			require.ErrorContains(t, err, reason)
			require.Empty(t, trial.EventManager().Events())
			requireSameStores(t, app, c, trial)
		}
		reject(ctx, "missing Liquid delegation")
		seedLiquidDelegation(t, app, ctx, other, 9)
		missing, _ := ctx.CacheContext()
		app.accountKeeper.RemoveAccount(missing, app.accountKeeper.GetAccount(missing, pool))
		reject(missing, "invalid Community account")
		for _, addr := range []sdk.AccAddress{backer, pool} {
			incoming, _ := ctx.CacheContext()
			sk.SetRedelegationEntry(incoming, addr, f.alice.validator, val, header.Height,
				header.Time.Add(time.Hour), sdk.NewInt(1), sdk.OneDec(), sdk.OneDec())
			reject(incoming, "unexpected redelegation")
		}

		full, _ := ctx.CacheContext()
		for i := uint32(0); i < sk.GetParams(full).MaxEntries; i++ {
			end := header.Time.Add(time.Duration(i) * time.Hour)
			sk.SetUnbondingDelegationEntry(full, pool, val, header.Height, end, sdk.ZeroInt())
		}
		reject(full, staking.ErrMaxUnbondingDelegationEntries.Error())

		// Same-height entries merge in the SDK. Reject the ambiguous
		// entry after staking has written the new ID and queue index.
		merge, _ := ctx.CacheContext()
		end := header.Time.Add(sk.UnbondingTime(merge))
		sk.SetUnbondingDelegationEntry(merge, pool, val, header.Height, end, sdk.ZeroInt())
		reject(merge, "expected a new Community unbonding")

		clean, _ := ctx.CacheContext()
		updated, err := app.rehearseSavingsClosure(clean, versions, funding)
		require.NoError(t, err)
		require.Equal(t, uint64(2), updated[savings.ModuleName])
		requireRetiredSubspace(t, app, clean, savings.ModuleName)
		checkRepairInvariants(t, app, clean)
	})
}

// Releasing even one share for zero whole ukava changes the validator rate.
// Both wallets keep their shares until they exit. Here one ukava of rounding
// moves from the second unbonding to the first, with the same total payout.
func TestV029SavingsClosureSharedRate(t *testing.T) {
	g := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	run := newProtocolAppRunner(t, g.ChainID, config)
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, g)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f := seedBKAVA(t, app, ctx, config.TxConfig)
		sk := app.stakingKeeper
		cons := votes[1].Validator
		sk.Slash(ctx, cons.Address, ctx.BlockHeight(), cons.Power, sdk.MustNewDecFromStr("0.2"))
		v, found := sk.GetValidatorByConsAddr(ctx, cons.Address)
		require.True(t, found)
		val := v.GetOperator()
		// At 0.8 ukava per share, this gives Liquid 620,000,003.75 shares.
		seedLiquidDelegation(t, app, ctx, v, 496_000_003)
		denom := app.liquidKeeper.GetLiquidStakingTokenDenom(val)
		coin := func(n int64) sdk.Coin { return sdk.NewInt64Coin(denom, n) }
		first, second := coin(400_000_001), coin(220_000_001)
		funds := TestApp{App: *app}
		require.NoError(t, funds.FundAccount(ctx, f.alice.addr, sdk.NewCoins(first)))
		require.NoError(t, funds.FundAccount(ctx, f.bob, sdk.NewCoins(second)))
		addSavingsResidual(t, app, ctx, sdk.NewCoins(coin(1)))

		pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
		backer := app.accountKeeper.GetModuleAddress(liquid.ModuleName)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		for _, tc := range []struct {
			name          string
			retire        bool
			first, second int64
		}{
			{"retain", false, 320_000_000, 176_000_001},
			{"retire", true, 320_000_001, 176_000_000},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, _ := ctx.CacheContext()
				upgrade := app.runV029Upgrade
				if tc.retire {
					upgrade = app.rehearseSavingsClosure
				}
				_, err := upgrade(c, versions, liquidRewardFunding{})
				require.NoError(t, err)
				queued, found := sk.GetUnbondingDelegation(c, pool, val)
				require.Equal(t, tc.retire, found)
				if found {
					require.Len(t, queued.Entries, 1)
					require.True(t, queued.Entries[0].Balance.IsZero())
				}
				opening, found := sk.GetValidator(c, val)
				require.True(t, found)
				unbond := func(holder sdk.AccAddress, amount sdk.Coin, want int64) {
					t.Helper()
					quote := opening.TokensFromShares(sdk.NewDecFromInt(amount.Amount)).TruncateInt()
					paid, _, err := app.liquidKeeper.BurnUndelegate(c, holder, val, amount)
					require.NoError(t, err)
					require.Equal(t, sdk.NewInt(want), paid)
					require.True(t, paid.GTE(quote))
				}
				unbond(f.alice.addr, first, tc.first)
				unbond(f.bob, second, tc.second)
				supply := app.bankKeeper.GetSupply(c, denom)
				require.Equal(t, tc.retire, supply.IsZero())
				d, found := sk.GetDelegation(c, backer, val)
				require.True(t, found)
				require.Equal(t, sdk.MustNewDecFromStr("0.75"), d.Shares.Sub(sdk.NewDecFromInt(supply.Amount)))
				checkRepairInvariants(t, app, c)
				checkSavingsInvariants(t, app, c)
			})
		}
	})
}
