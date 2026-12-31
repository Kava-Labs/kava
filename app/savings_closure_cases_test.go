package app

import (
	"slices"
	"strconv"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	dist "github.com/cosmos/cosmos-sdk/x/distribution/types"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	community "github.com/kava-labs/kava/x/community/types"
	earn "github.com/kava-labs/kava/x/earn/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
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
				updated, err := app.runV029Upgrade(c, versions, repairFunding(c, tc.repair))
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
				var id uint64
				completion := ""
				pending := sdk.ZeroInt()
				if queued {
					require.Len(t, ubd.Entries, 1)
					id = ubd.Entries[0].UnbondingId
					require.NotZero(t, id)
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
					if event.Type == savingsBKAVARetired || event.Type == savingsResidualTransferred {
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
						sdk.NewAttribute("pending_ukava", pending.String()), sdk.NewAttribute("unbonding_id", strconv.FormatUint(id, 10)),
						sdk.NewAttribute("completion_time", completion)),
				}, receipts)
				if tc.wallet > 0 {
					checkRemainingWallet(t, app, c, val, f.bob, coin(tc.wallet))
				}
				checkSavingsInvariants(t, app, c)
				checkRepairInvariants(t, app, c)
				again, _ := c.CacheContext()
				_, err = app.runV029Upgrade(again, updated, liquidRewardFunding{})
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
					return app.runV029Upgrade(c, from, liquidRewardFunding{})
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
			_, err := app.runV029Upgrade(trial, versions, funding)
			require.ErrorContains(t, err, reason)
			require.Empty(t, trial.EventManager().Events())
			requireSameStores(t, app, c, trial)
		}
		reject(ctx, "missing Liquid delegation")
		seedLiquidDelegation(t, app, ctx, other, 9)
		missing, _ := ctx.CacheContext()
		app.accountKeeper.RemoveAccount(missing, app.accountKeeper.GetAccount(missing, pool))
		reject(missing, "invalid Community account")
		t.Run("zero validator tokens with no survivors", func(t *testing.T) {
			bad, _ := ctx.CacheContext()
			change, found := sk.GetValidator(bad, val)
			require.True(t, found)
			change.Tokens = sdk.ZeroInt()
			sk.SetValidator(bad, change)
			reject(bad, "invalid Liquid backing")
		})
		t.Run("redirect Liquid", func(t *testing.T) {
			bad, _ := ctx.CacheContext()
			require.NoError(t, app.distrKeeper.SetWithdrawAddr(bad, backer, f.bob))
			reject(bad, "unexpected Liquid reward recipient")
		})
		t.Run("redirect Community", func(t *testing.T) {
			bad, _ := ctx.CacheContext()
			require.NoError(t, app.distrKeeper.SetWithdrawAddr(bad, pool, f.bob))
			reject(bad, "unexpected redelegation or reward recipient")
		})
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

		// The same height and deadline would merge in SDK AddEntry.
		merge, _ := ctx.CacheContext()
		end := header.Time.Add(sk.UnbondingTime(merge))
		sk.SetUnbondingDelegationEntry(merge, pool, val, header.Height, end, sdk.ZeroInt())
		reject(merge, "would merge Community unbonding")

		clean, _ := ctx.CacheContext()
		updated, err := app.runV029Upgrade(clean, versions, funding)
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
				var err error
				if tc.retire {
					_, err = app.runV029Upgrade(c, versions, liquidRewardFunding{})
				} else {
					// Control stops before retiring this fully backed deposit.
					_, err = app.migrateV029(c, versions)
				}
				require.NoError(t, err)
				queued, found := sk.GetUnbondingDelegation(c, pool, val)
				require.Equal(t, tc.retire, found)
				if found {
					require.Len(t, queued.Entries, 1)
					require.True(t, queued.Entries[0].Balance.IsZero())
				}
				unbond := func(holder sdk.AccAddress, amount sdk.Coin, want int64) {
					t.Helper()
					current, found := sk.GetValidator(c, val)
					require.True(t, found)
					_, quote := current.RemoveDelShares(sdk.NewDecFromInt(amount.Amount))
					paid, _, err := app.liquidKeeper.BurnUndelegate(c, holder, val, amount)
					require.NoError(t, err)
					require.Equal(t, sdk.NewInt(want), paid)
					require.Equal(t, quote, paid)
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

// The only Savings record left at cutoff is Earn's unmatched deposit.
// A failure on the second validator must discard the first entry, its
// indexes and events. The corrected retry must match a clean upgrade.
func TestV029SavingsClosureQueues(t *testing.T) {
	g := internalTestnetGenesis(t)
	run := newProtocolAppRunner(t, g.ChainID, MakeEncodingConfig())
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, g)
		ctx := nextProtocolBlock(t, app, &header, votes)
		sk := app.stakingKeeper
		pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		var residual sdk.Coins
		for _, vote := range votes {
			v, found := sk.GetValidatorByConsAddr(ctx, vote.Validator.Address)
			require.True(t, found)
			seedLiquidDelegation(t, app, ctx, v, 9)
			denom := app.liquidKeeper.GetLiquidStakingTokenDenom(v.GetOperator())
			residual = residual.Add(sdk.NewInt64Coin(denom, 9))
		}
		addSavingsResidual(t, app, ctx, residual)
		first, err := liquid.ParseLiquidStakingTokenDenom(residual[0].Denom)
		require.NoError(t, err)
		last, err := liquid.ParseLiquidStakingTokenDenom(residual[1].Denom)
		require.NoError(t, err)
		wallet := sdk.AccAddress(first)
		deadline := ctx.BlockTime().Add(sk.UnbondingTime(ctx))
		maxEntries := int(sk.MaxEntries(ctx))
		require.Greater(t, maxEntries, 1)
		// A different height with the same deadline, or the same height
		// with a different deadline, must not be classified as a merge.
		add := func(c sdk.Context, owner sdk.AccAddress, i int) {
			height := c.BlockHeight()
			if i == 0 {
				height--
			}
			end := deadline.Add(-time.Duration(i) * time.Second)
			ubd := sk.SetUnbondingDelegationEntry(c, owner, last, height, end, sdk.ZeroInt())
			sk.InsertUBDQueue(c, ubd, end)
		}
		for i := range maxEntries {
			add(ctx, wallet, i)
			if i < maxEntries-1 {
				add(ctx, pool, i)
			}
		}
		previous, ok := sk.GetUnbondingDelegation(ctx, pool, last)
		require.True(t, ok)
		full, _ := sk.GetUnbondingDelegation(ctx, wallet, last)
		clean, _ := ctx.CacheContext()
		updated, err := app.runV029Upgrade(clean, versions, liquidRewardFunding{})
		require.NoError(t, err)
		require.Empty(t, app.savingsKeeper.GetAllDeposits(clean))
		require.Empty(t, app.savingsKeeper.GetSavingsModuleAccountBalances(clean))
		unchanged, _ := sk.GetUnbondingDelegation(clean, wallet, last)
		require.Equal(t, full, unchanged)
		queued, _ := sk.GetUnbondingDelegation(clean, pool, last)
		require.Len(t, queued.Entries, maxEntries)
		require.Equal(t, previous.Entries, queued.Entries[:maxEntries-1])
		entry := queued.Entries[maxEntries-1]
		require.True(t, entry.CompletionTime.Equal(deadline))
		require.Equal(t, sdk.NewInt(9), entry.Balance)
		earlier, _ := sk.GetUnbondingDelegation(clean, pool, first)
		require.Len(t, earlier.Entries, 1)
		require.Equal(t, earlier.Entries[0].UnbondingId+1, entry.UnbondingId)
		checkRepairInvariants(t, app, clean)

		conflict, _ := ctx.CacheContext()
		merge := previous
		merge.Entries = slices.Clone(previous.Entries)
		merge.Entries[0].CreationHeight = ctx.BlockHeight()
		sk.SetUnbondingDelegation(conflict, merge)
		retry, _ := conflict.CacheContext()
		_, err = app.runV029Upgrade(retry, versions, liquidRewardFunding{})
		require.ErrorContains(t, err, "would merge Community unbonding")
		require.ErrorContains(t, err, last.String())
		require.Empty(t, retry.EventManager().Events())
		requireSameStores(t, app, conflict, retry)
		sk.SetUnbondingDelegation(retry, previous)
		again, err := app.runV029Upgrade(retry, versions, liquidRewardFunding{})
		require.NoError(t, err)
		require.Equal(t, updated, again)
		require.Equal(t, clean.EventManager().Events(), retry.EventManager().Events())
		requireSameStores(t, app, clean, retry)

		// All nine shares on the last validator now belong to a wallet.
		// Its unmatched coins can burn even with no Community slot left.
		zero, _ := ctx.CacheContext()
		add(zero, pool, maxEntries-1)
		want, _ := sk.GetUnbondingDelegation(zero, pool, last)
		funds := TestApp{App: *app}
		require.NoError(t, funds.FundAccount(zero, wallet, sdk.NewCoins(residual[1])))
		_, err = app.runV029Upgrade(zero, versions, liquidRewardFunding{})
		require.NoError(t, err)
		got, _ := sk.GetUnbondingDelegation(zero, pool, last)
		require.Equal(t, want, got)
		require.Equal(t, residual[1], app.bankKeeper.GetSupply(zero, residual[1].Denom))
		require.Empty(t, app.savingsKeeper.GetAllDeposits(zero))
		checkRepairInvariants(t, app, zero)
	})
}

// Returning ukava can increase a payout capped by the Community balance.
// The existing staking payout still pays at most the 20 ukava accrued.
func TestV029SavingsClosureCommunityPayout(t *testing.T) {
	g := internalTestnetGenesis(t)
	run := newProtocolAppRunner(t, g.ChainID, MakeEncodingConfig())
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, g)
		ctx := nextProtocolBlock(t, app, &header, votes)
		pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
		fees := app.accountKeeper.GetModuleAddress(auth.FeeCollectorName)
		bank, keeper := app.bankKeeper, app.communityKeeper
		for _, available := range []int64{0, 5, 20, 100} {
			c, _ := ctx.CacheContext()
			excess := bank.GetBalance(c, pool, "ukava").Sub(ukava(available))
			require.NoError(t, bank.SendCoinsFromModuleToModule(
				c, community.ModuleName, kavadist.ModuleName, sdk.NewCoins(excess)))
			addSavingsResidual(t, app, c, sdk.NewCoins(ukava(7), sdk.NewInt64Coin("bnb", 2)))
			keeper.SetParams(c, community.NewParams(sdk.NewDec(10)))
			keeper.SetStakingRewardsState(c, community.NewStakingRewardsState(c.BlockTime().Add(-2*time.Second), sdk.ZeroDec()))
			before := bank.GetAllBalances(c, pool)
			opening := bank.GetBalance(c, fees, "ukava")
			_, err := app.runV029Upgrade(c, app.upgradeKeeper.GetModuleVersionMap(c), liquidRewardFunding{})
			require.NoError(t, err)
			require.Empty(t, app.savingsKeeper.GetAllDeposits(c))
			require.Empty(t, app.savingsKeeper.GetSavingsModuleAccountBalances(c))
			keeper.PayoutAccumulatedStakingRewards(c)
			paid := ukava(min(20, available+7))
			require.Equal(t, opening.Add(paid), bank.GetBalance(c, fees, "ukava"))
			require.Equal(t, before.Add(sdk.NewInt64Coin("bnb", 2), ukava(7)).Sub(paid), bank.GetAllBalances(c, pool))
			keeper.PayoutAccumulatedStakingRewards(c)
			require.Equal(t, opening.Add(paid), bank.GetBalance(c, fees, "ukava"))
		}
	})
}

// Ordinary undelegation of the operator's own stake leaves only Liquid on
// a jailed validator. The SDK removes it when the last delegation exits
// after the validator unbonds. Its commission and Community's later payment
// are distinct obligations.
func TestV029SavingsClosureLastDelegation(t *testing.T) {
	g := internalTestnetGenesis(t)
	run := newProtocolAppRunner(t, g.ChainID, MakeEncodingConfig())
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, g)
		ctx := nextProtocolBlock(t, app, &header, votes)
		sk := app.stakingKeeper
		v, ok := sk.GetValidatorByConsAddr(ctx, votes[1].Validator.Address)
		require.True(t, ok)
		val := v.GetOperator()
		operator := sdk.AccAddress(val)
		seedLiquidDelegation(t, app, ctx, v, 13)
		coin := sdk.NewInt64Coin(app.liquidKeeper.GetLiquidStakingTokenDenom(val), 13)
		addSavingsResidual(t, app, ctx, sdk.NewCoins(coin))
		delegation, ok := sk.GetDelegation(ctx, operator, val)
		require.True(t, ok)
		end, err := sk.Undelegate(ctx, operator, val, delegation.Shares)
		require.NoError(t, err)
		pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)

		finish := func() {
			app.EndBlock(abci.RequestEndBlock{Height: header.Height})
			app.Commit()
		}
		finish()
		ctx = nextProtocolBlock(t, app, &header, votes[:1])
		v, ok = sk.GetValidator(ctx, val)
		require.True(t, ok)
		require.True(t, v.Jailed && v.IsUnbonding())
		// Add both a payable commission and fractional dust.
		d := app.distrKeeper
		funds := TestApp{App: *app}
		require.NoError(t, funds.FundModuleAccount(ctx, dist.ModuleName, sdk.NewCoins(ukava(8))))
		accrued := d.GetValidatorAccumulatedCommission(ctx, val)
		accrued.Commission = accrued.Commission.Add(sdk.NewDecCoinFromDec("ukava", sdk.NewDecWithPrec(725, 2)))
		d.SetValidatorAccumulatedCommission(ctx, val, accrued)
		out := d.GetValidatorOutstandingRewards(ctx, val)
		out.Rewards = out.Rewards.Add(sdk.NewDecCoinFromCoin(ukava(8)))
		d.SetValidatorOutstandingRewards(ctx, val, out)
		want, _ := accrued.Commission.TruncateDecimal()

		unbonding, _ := ctx.CacheContext()
		require.NoError(t, d.SetWithdrawAddr(unbonding, operator, pool))
		beforePool := app.bankKeeper.GetAllBalances(unbonding, pool)
		_, err = app.runV029Upgrade(unbonding, versions, liquidRewardFunding{})
		require.NoError(t, err)
		v, ok = sk.GetValidator(unbonding, val)
		require.True(t, ok)
		require.True(t, v.Jailed && v.IsUnbonding() && v.DelegatorShares.IsZero())
		require.Equal(t, beforePool, app.bankKeeper.GetAllBalances(unbonding, pool))
		checkRepairInvariants(t, app, unbonding)
		// The validator matures before the new Community unbonding.
		mature := unbonding.WithBlockTime(v.UnbondingTime).WithBlockHeight(header.Height + 1)
		sk.UnbondAllMatureValidators(mature)
		_, ok = sk.GetValidator(mature, val)
		require.False(t, ok)
		require.Equal(t, beforePool.Add(want...), app.bankKeeper.GetAllBalances(mature, pool))
		pending, ok := sk.GetUnbondingDelegation(mature, pool, val)
		require.True(t, ok)
		require.Len(t, pending.Entries, 1)
		require.True(t, pending.Entries[0].CompletionTime.After(mature.BlockTime()))
		checkRepairInvariants(t, app, mature)
		finish()

		header.Time = end
		nextProtocolBlock(t, app, &header, votes[:1])
		finish()
		ctx = nextProtocolBlock(t, app, &header, votes[:1])
		v, ok = sk.GetValidator(ctx, val)
		require.True(t, ok)
		require.True(t, v.Jailed && v.IsUnbonded())
		require.Equal(t, sdk.NewDec(13), v.DelegatorShares)
		// The public SDK setter rejects blocked addresses. A malformed
		// stored recipient must still roll back an unsuccessful final hook.
		bad, _ := ctx.CacheContext()
		blocked := app.accountKeeper.GetModuleAddress(savings.ModuleName)
		require.Error(t, d.SetWithdrawAddr(bad, operator, blocked))
		d.SetDelegatorWithdrawAddr(bad, operator, blocked)
		attempt, _ := bad.CacheContext()
		_, err = app.runV029Upgrade(attempt, versions, liquidRewardFunding{})
		require.ErrorContains(t, err, "unsettled rewards for removed validator")
		require.Empty(t, attempt.EventManager().Events())
		requireSameStores(t, app, bad, attempt)

		recipient := app.accountKeeper.GetModuleAddress(earn.ModuleName)
		require.NoError(t, d.SetWithdrawAddr(ctx, operator, recipient))
		before := app.bankKeeper.GetAllBalances(ctx, recipient)
		_, err = app.runV029Upgrade(ctx, versions, liquidRewardFunding{})
		require.NoError(t, err)
		require.Equal(t, before.Add(want...), app.bankKeeper.GetAllBalances(ctx, recipient))
		_, ok = sk.GetValidator(ctx, val)
		require.False(t, ok)
		ubd, ok := sk.GetUnbondingDelegation(ctx, pool, val)
		require.True(t, ok)
		require.Len(t, ubd.Entries, 1)
		require.Equal(t, sdk.NewInt(13), ubd.Entries[0].Balance)
		checkRepairInvariants(t, app, ctx)
		finish()

		header.Time = ubd.Entries[0].CompletionTime
		ctx = nextProtocolBlock(t, app, &header, votes[:1])
		opening := app.bankKeeper.GetBalance(ctx, pool, "ukava")
		finish()
		ctx = app.NewContext(true, header)
		require.Equal(t, opening.Add(ukava(13)), app.bankKeeper.GetBalance(ctx, pool, "ukava"))
		_, ok = sk.GetUnbondingDelegation(ctx, pool, val)
		require.False(t, ok)
		checkRepairInvariants(t, app, ctx)
	})
}
