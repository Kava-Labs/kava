package app

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	earnkeeper "github.com/kava-labs/kava/x/earn/keeper"
	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

func TestBKAVACustody(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		empty, err := readBKAVACustody(app, ctx)
		require.NoError(t, err)
		require.Empty(t, empty.byDenom)

		f := seedBKAVA(t, app, ctx, config.TxConfig)
		before, err := readBKAVACustody(app, ctx)
		require.NoError(t, err)
		require.Equal(t, 2, before.owners)
		require.Equal(t, &bkavaCustody{
			supply: f.coin(25).Amount, bank: f.coin(19).Amount, direct: f.coin(4).Amount, earn: f.coin(15).Amount,
			delegated: sdk.NewDec(25_000_000), vaultShares: sdk.NewDec(12_000_000),
			owners: 2, floored: f.coin(15).Amount,
		}, before.byDenom[f.denom])

		t.Run("unmatched backing and rounding are distinct", func(t *testing.T) {
			cache, _ := ctx.CacheContext()
			// Move half a share between owners. The two independently floored
			// claims on 15 bKAVA leave a single base unit in the first vault.
			setShares := func(addr sdk.AccAddress, amount string) {
				share := earn.NewVaultShare(f.denom, sdk.MustNewDecFromStr(amount))
				app.earnKeeper.SetVaultShareRecord(cache, earn.NewVaultShareRecord(addr, earn.NewVaultShares(share)))
			}
			setShares(f.alice.addr, "8000000.5")
			setShares(f.bob, "3999999.5")

			// A different validator has a Savings deposit for Earn and no vault.
			val, found := app.stakingKeeper.GetValidatorByConsAddr(cache, votes[1].Validator.Address)
			require.True(t, found)
			denom := app.liquidKeeper.GetLiquidStakingTokenDenom(val.GetOperator())
			coin := sdk.NewInt64Coin(denom, 7)
			funds := TestApp{App: *app}
			seedLiquidDelegation(t, app, cache, val, 9)
			require.NoError(t, funds.FundModuleAccount(cache, savings.ModuleAccountName, sdk.NewCoins(coin)))
			earnAddr := app.accountKeeper.GetModuleAccount(cache, earn.ModuleName).GetAddress()
			app.savingsKeeper.SetDeposit(cache, savings.NewDeposit(earnAddr, sdk.NewCoins(f.coin(15), coin)))

			inv, err := readBKAVACustody(app, cache)
			require.NoError(t, err)
			require.Len(t, inv.byDenom, 2)
			unmatched, rounding := inv.byDenom[f.denom].residuals()
			require.Equal(t, sdk.ZeroInt(), unmatched)
			require.Equal(t, sdk.OneInt(), rounding)
			unmatched, rounding = inv.byDenom[denom].residuals()
			require.Equal(t, coin.Amount, unmatched)
			require.Equal(t, sdk.ZeroInt(), rounding)
			require.Equal(t, sdk.NewDec(9), inv.byDenom[denom].delegated)
			require.Equal(t, sdk.ZeroInt(), inv.byDenom[denom].uncovered())

			// The full inventory must agree with the validator-specific check.
			all := mustReadEarnCustody(t, app, cache)
			require.Equal(t, sdk.NewCoins(coin), all.unmatched)
			require.Equal(t, sdk.NewCoins(f.coin(4)), all.direct)
			require.Equal(t, inv.byDenom[f.denom].floored, all.vaults[f.denom].floored)

			// One owner may have shares in both vaults.
			alice, found := app.earnKeeper.GetVaultShareRecord(cache, f.alice.addr)
			require.True(t, found)
			app.earnKeeper.SetVaultRecord(cache, earn.NewVaultRecord(denom, sdk.NewDec(7)))
			alice.Shares = earn.NewVaultShares(alice.Shares[0], earn.NewVaultShare(denom, sdk.NewDec(7)))
			app.earnKeeper.SetVaultShareRecord(cache, alice)
			mixed, err := readBKAVACustody(app, cache)
			require.NoError(t, err)
			require.Equal(t, 2, mixed.owners)
			require.Equal(t, 1, mixed.byDenom[denom].owners)
			require.Equal(t, coin.Amount, mixed.byDenom[denom].floored)
			require.Empty(t, mustReadEarnCustody(t, app, cache).unmatched)
		})

		t.Run("detect changed owner with identical balances", func(t *testing.T) {
			cache, _ := ctx.CacheContext()
			app.savingsKeeper.SetDeposit(cache, savings.NewDeposit(f.bob, sdk.NewCoins(f.coin(4))))
			app.savingsKeeper.DeleteDeposit(cache, savings.Deposit{Depositor: f.alice.addr})
			after, err := readBKAVACustody(app, cache)
			require.NoError(t, err)
			require.Equal(t, before.byDenom, after.byDenom)
			require.NotEqual(t, before.ownerDigest, after.ownerDigest)
		})

		t.Run("owner shares without a vault", func(t *testing.T) {
			cache, _ := ctx.CacheContext()
			app.earnKeeper.DeleteVaultRecord(cache, f.denom)
			_, err := readBKAVACustody(app, cache)
			require.ErrorContains(t, err, "vault shares")
		})

		t.Run("Savings custody mismatch", func(t *testing.T) {
			cache, _ := ctx.CacheContext()
			app.savingsKeeper.SetDeposit(cache, savings.NewDeposit(f.alice.addr, sdk.NewCoins(f.coin(5))))
			_, err := readBKAVACustody(app, cache)
			require.ErrorContains(t, err, "Savings balance")
		})

		t.Run("missing Savings strategy", func(t *testing.T) {
			cache, _ := ctx.CacheContext()
			app.earnKeeper.SetParams(cache, earn.Params{})
			_, err := readBKAVACustody(app, cache)
			require.ErrorContains(t, err, "Savings strategy")
		})

		t.Run("invalid validator in wallet only", func(t *testing.T) {
			cache, _ := ctx.CacheContext()
			coin := sdk.NewInt64Coin("bkava-invalid", 1)
			require.NoError(t, TestApp{App: *app}.FundAccount(cache, f.bob, sdk.NewCoins(coin)))
			_, err := readBKAVACustody(app, cache)
			require.ErrorContains(t, err, "invalid validator")
		})
	})
}

func seedLiquidDelegation(t *testing.T, app *App, ctx sdk.Context, val staking.Validator, amount int64) {
	t.Helper()
	funds := TestApp{App: *app}
	require.NoError(t, funds.FundModuleAccount(ctx, liquid.ModuleAccountName, sdk.NewCoins(ukava(amount))))
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
	_, err := app.stakingKeeper.Delegate(ctx, backer, sdk.NewInt(amount), staking.Unbonded, val, true)
	require.NoError(t, err)
}

func TestBKAVABurnCoverage(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f := seedBKAVA(t, app, ctx, config.TxConfig)

		// At a second validator, 3 ukava buy 3.75 shares after a 20% slash.
		// Seed 4 outstanding base units to exercise an existing shortfall.
		v := votes[1].Validator
		app.stakingKeeper.Slash(ctx, v.Address, header.Height, v.Power, sdk.MustNewDecFromStr("0.2"))
		val, found := app.stakingKeeper.GetValidatorByConsAddr(ctx, v.Address)
		require.True(t, found)
		seedLiquidDelegation(t, app, ctx, val, 3)
		denom := app.liquidKeeper.GetLiquidStakingTokenDenom(val.GetOperator())
		wallet := sdk.NewInt64Coin(denom, 4)
		require.NoError(t, TestApp{App: *app}.FundAccount(ctx, f.alice.addr, sdk.NewCoins(wallet)))
		before, err := readBKAVACustody(app, ctx)
		require.NoError(t, err)
		require.Equal(t, sdk.MustNewDecFromStr("3.75"), before.byDenom[denom].delegated)
		require.Equal(t, sdk.OneInt(), before.byDenom[denom].uncovered())
		require.Equal(t, sdk.ZeroInt(), before.byDenom[f.denom].uncovered())

		burn := liquid.NewMsgBurnDerivative(f.alice.addr, val.GetOperator(), wallet)
		unbond := liquid.NewMsgBurnUndelegate(f.alice.addr, val.GetOperator(), wallet)
		for _, msg := range []sdk.Msg{&burn, &unbond} {
			res := f.alice.tryDeliver(t, app, ctx, msg)
			require.Equal(t, staking.ErrNotEnoughDelegationShares.Codespace(), res.Codespace, res.Log)
			require.Equal(t, staking.ErrNotEnoughDelegationShares.ABCICode(), res.Code, res.Log)
			require.Equal(t, wallet, app.bankKeeper.GetBalance(ctx, f.alice.addr, denom))
			after, err := readBKAVACustody(app, ctx)
			require.NoError(t, err)
			require.Equal(t, before, after)
			_, found := app.stakingKeeper.GetUnbondingDelegation(ctx, f.alice.addr, val.GetOperator())
			require.False(t, found)
		}

		burn.Amount = sdk.NewInt64Coin(denom, 3)
		f.alice.deliver(t, app, ctx, &burn)
		partial, err := readBKAVACustody(app, ctx)
		require.NoError(t, err)
		require.Equal(t, sdk.MustNewDecFromStr("0.75"), partial.byDenom[denom].delegated)
		require.Equal(t, sdk.OneInt(), partial.byDenom[denom].uncovered())
		require.Equal(t, sdk.NewInt64Coin(denom, 1), app.bankKeeper.GetBalance(ctx, f.alice.addr, denom))
	})
}

// A burn requests one staking share per bKAVA base unit even after a slash.
// Earn shares have a separate exchange rate against the vault's Savings deposit.
type bkavaCustody struct {
	supply, bank, direct, earn sdkmath.Int
	delegated, vaultShares     sdk.Dec
	owners                     int
	floored                    sdkmath.Int
}

type bkavaInventory struct {
	byDenom map[string]*bkavaCustody
	owners  int
	// Detect ownership changes even when all per-validator totals still match.
	ownerDigest []byte
}

func (inv bkavaInventory) row(denom string) *bkavaCustody {
	if inv.byDenom[denom] == nil {
		inv.byDenom[denom] = &bkavaCustody{
			supply: sdk.ZeroInt(), bank: sdk.ZeroInt(), direct: sdk.ZeroInt(), earn: sdk.ZeroInt(),
			delegated: sdk.ZeroDec(), vaultShares: sdk.ZeroDec(), floored: sdk.ZeroInt(),
		}
	}
	return inv.byDenom[denom]
}

func isBKAVADenom(denom string) bool {
	// Include malformed and missing validators so validation can flag them.
	return strings.HasPrefix(denom, liquid.DefaultDerivativeDenom+liquid.DenomSeparator)
}

// Read only from a discarded cache. Include denominations appearing in any
// store, including wallet-only supply and deposits without vault records.
func readBKAVACustody(app *App, ctx sdk.Context) (bkavaInventory, error) {
	ctx, _ = ctx.CacheContext()
	inv := bkavaInventory{byDenom: make(map[string]*bkavaCustody)}
	// Check every vault's recorded supply against owner shares before dividing.
	if msg, broken := earnkeeper.AllInvariants(app.earnKeeper)(ctx); broken {
		return inv, fmt.Errorf("earn: %s", msg)
	}
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
	app.stakingKeeper.IterateDelegatorDelegations(ctx, backer, func(d staking.Delegation) bool {
		inv.row(app.liquidKeeper.GetLiquidStakingTokenDenom(d.GetValidatorAddr())).delegated = d.Shares
		return false
	})
	app.bankKeeper.IterateTotalSupply(ctx, func(c sdk.Coin) bool {
		if isBKAVADenom(c.Denom) {
			inv.row(c.Denom).supply = c.Amount
		}
		return false
	})
	account := app.accountKeeper.GetModuleAddress(savings.ModuleAccountName)
	for _, c := range app.bankKeeper.GetAllBalances(ctx, account) {
		if isBKAVADenom(c.Denom) {
			inv.row(c.Denom).bank = c.Amount
		}
	}
	inv.readDeposits(app, ctx)
	for _, denom := range slices.Sorted(maps.Keys(inv.byDenom)) {
		if !app.liquidKeeper.IsDerivativeDenom(ctx, denom) {
			return inv, fmt.Errorf("%s: invalid validator", denom)
		}
		row := inv.byDenom[denom]
		if row.vaultShares.IsPositive() {
			// GetVaultTotalValue uses the first configured strategy.
			v, found := app.earnKeeper.GetAllowedVault(ctx, denom)
			if !found || len(v.Strategies) == 0 || v.Strategies[0] != earn.STRATEGY_TYPE_SAVINGS {
				return inv, fmt.Errorf("%s: missing Savings strategy", denom)
			}
		}
		if err := row.check(); err != nil {
			return inv, fmt.Errorf("%s: %w", denom, err)
		}
	}
	return inv, nil
}

func (inv *bkavaInventory) readDeposits(app *App, ctx sdk.Context) {
	earnAddr := app.accountKeeper.GetModuleAddress(earn.ModuleName)
	digest := sha256.New()
	app.savingsKeeper.IterateDeposits(ctx, func(d savings.Deposit) bool {
		for _, c := range d.Amount {
			if !isBKAVADenom(c.Denom) {
				continue
			}
			row := inv.row(c.Denom)
			if d.Depositor.Equals(earnAddr) {
				row.earn = c.Amount
			} else {
				row.direct = row.direct.Add(c.Amount)
				fmt.Fprintf(digest, "savings %x %s\n", d.Depositor.Bytes(), c)
			}
		}
		return false
	})
	app.earnKeeper.IterateVaultRecords(ctx, func(v earn.VaultRecord) bool {
		if isBKAVADenom(v.TotalShares.Denom) {
			inv.row(v.TotalShares.Denom).vaultShares = v.TotalShares.Amount
		}
		return false
	})
	app.earnKeeper.IterateVaultShareRecords(ctx, func(record earn.VaultShareRecord) bool {
		holder := false
		for _, s := range record.Shares {
			if !isBKAVADenom(s.Denom) {
				continue
			}
			holder = true
			row := inv.row(s.Denom)
			row.owners++
			// Floor each owner's fraction independently against the same backing.
			value := floorVaultAssets(row.earn, s.Amount, row.vaultShares)
			row.floored = row.floored.Add(value)
			fmt.Fprintf(digest, "earn %x %s %s\n", record.Depositor.Bytes(), s.Denom, s.Amount)
		}
		if holder {
			inv.owners++
		}
		return false
	})
	inv.ownerDigest = digest.Sum(nil)
}

func (r bkavaCustody) check() error {
	switch {
	case !r.bank.Equal(r.direct.Add(r.earn)):
		return fmt.Errorf("Savings balance %s differs from direct %s plus Earn %s", r.bank, r.direct, r.earn)
	case r.bank.GT(r.supply):
		return fmt.Errorf("Savings balance %s exceeds supply %s", r.bank, r.supply)
	case r.supply.IsPositive() && r.delegated.IsZero():
		return fmt.Errorf("missing Liquid delegation for supply %s", r.supply)
	case r.vaultShares.IsPositive() && r.earn.IsZero():
		return fmt.Errorf("Earn shares %s have no Savings backing", r.vaultShares)
	case r.floored.GT(r.earn):
		return fmt.Errorf("owner values %s exceed Earn backing %s", r.floored, r.earn)
	}
	return nil
}

// Both amounts are observations. No recipient or distribution rule is implied.
func (r bkavaCustody) residuals() (unmatched, rounding sdkmath.Int) {
	if r.vaultShares.IsZero() {
		return r.earn, sdk.ZeroInt()
	}
	return sdk.ZeroInt(), r.earn.Sub(r.floored)
}

// Project custody after both direct deposits and all active vaults have
// been returned. Each validator retains the same supply and delegation.
func (inv bkavaInventory) afterSavings() bkavaInventory {
	after := bkavaInventory{byDenom: make(map[string]*bkavaCustody), ownerDigest: sha256.New().Sum(nil)}
	for denom, row := range inv.byDenom {
		keep, _ := row.residuals()
		r := after.row(denom)
		r.supply, r.delegated = row.supply, row.delegated
		r.bank, r.earn = keep, keep
	}
	return after
}

// Count whole base units that cannot be burned against this delegation.
// A surplus with one validator cannot cover a burn with another.
func (r bkavaCustody) uncovered() sdkmath.Int {
	return sdkmath.MaxInt(sdk.ZeroInt(), r.supply.Sub(r.delegated.TruncateInt()))
}
