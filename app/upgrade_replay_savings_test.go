//go:build upgrade_replay && rocksdb

package app

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/x/earn/settlement"
	earn "github.com/kava-labs/kava/x/earn/types"
	savings "github.com/kava-labs/kava/x/savings/types"
	swap "github.com/kava-labs/kava/x/swap/types"
)

func logSavingsEvents(height int64, events []abci.Event, saved savingsReturns, opening earnInventory) {
	h := sha256.New()
	for _, ev := range events {
		switch ev.Type {
		case settlement.EventPositionSettled, settlement.EventVaultSettled, settlement.EventDepositSettled:
			fmt.Fprint(h, ev.Type)
			for _, a := range ev.Attributes {
				fmt.Fprintf(h, "\t%s", a.Value)
			}
			fmt.Fprintln(h)
		}
	}
	fmt.Printf("Savings events height=%d vaults=%d positions=%d direct=%d sends=%d count=%d bytes=%d events_sha256=%x\n",
		height, len(opening.allocations), saved.positions, saved.direct, saved.sends, len(events),
		(&abci.ResponseBeginBlock{Events: events}).Size(), h.Sum(nil))
}

func checkSavingsRecords(t *testing.T, app *App, before, projected, after sdk.Context, opening earnInventory) {
	t.Helper()
	checkSavingsInvariants(t, app, after)
	requireRetiredSubspace(t, app, after, savings.ModuleName)
	left := mustReadEarnCustody(t, app, after)
	require.Empty(t, left.bank)
	require.Empty(t, left.saved)
	require.Empty(t, left.unmatched)
	require.Empty(t, app.savingsKeeper.GetAllDeposits(after))
	require.Empty(t, left.direct)
	require.Empty(t, left.allocations)
	// A removed validator can direct its commission to Earn. Preserve
	// the idle coins and include only separately projected SDK credits.
	addr := app.accountKeeper.GetModuleAddress(earn.ModuleName)
	require.Equal(t, app.bankKeeper.GetAllBalances(projected, addr), left.earnBank)
	require.Equal(t, app.earnKeeper.GetParams(before), app.earnKeeper.GetParams(after))
	lent, ok := app.hardKeeper.GetDeposit(before, addr)
	actual, found := app.hardKeeper.GetDeposit(after, addr)
	require.Equal(t, ok, found)
	require.Equal(t, lent, actual)
	// Filtering the original records checks the identity of every remaining
	// owner and the exact shares within mixed records, not only HARD totals.
	var vaults earn.VaultRecords
	for _, r := range app.earnKeeper.GetAllVaultRecords(before) {
		if opening.vaults[r.TotalShares.Denom].strategy == earn.STRATEGY_TYPE_HARD {
			vaults = append(vaults, r)
		}
	}
	require.Equal(t, vaults, app.earnKeeper.GetAllVaultRecords(after))
	var want earn.VaultShareRecords
	for _, r := range app.earnKeeper.GetAllVaultShareRecords(before) {
		r.Shares = slices.DeleteFunc(r.Shares, func(v earn.VaultShare) bool {
			return opening.vaults[v.Denom].strategy == earn.STRATEGY_TYPE_SAVINGS
		})
		if len(r.Shares) > 0 {
			want = append(want, r)
		}
	}
	require.Equal(t, want, app.earnKeeper.GetAllVaultShareRecords(after))
	pairs := app.evmutilKeeper.GetParams(before)
	require.Equal(t, pairs, app.evmutilKeeper.GetParams(after))
	for _, c := range opening.bank {
		want := app.bankKeeper.GetSupply(before, c.Denom)
		if isBKAVADenom(c.Denom) {
			want = want.SubAmount(opening.unmatched.AmountOf(c.Denom))
		}
		require.True(t, want.IsEqual(app.bankKeeper.GetSupply(after, c.Denom)), "supply of %s", c.Denom)
	}
}

// Project one net transfer per wallet from each module in discarded stores.
// This reference omits the per-position transfers and all settlement code.
func projectReturns(
	t *testing.T, app *App, before sdk.Context, module string, wallets map[string]sdk.Coins, denoms []string,
) sdk.Context {
	t.Helper()
	after, _ := before.CacheContext()
	for _, owner := range slices.Sorted(maps.Keys(wallets)) {
		coins := wallets[owner]
		if !coins.Empty() {
			addr, err := sdk.AccAddressFromBech32(owner)
			require.NoError(t, err)
			require.NoError(t, app.bankKeeper.SendCoinsFromModuleToAccount(after, module, addr, coins))
		}
	}
	sender := app.accountKeeper.GetModuleAddress(module)
	checkConversionReturns(t, app, before, after, sender, wallets, denoms)
	return after
}

// Use the last pre-upgrade commit on both process starts. Check the aggregate
// wallet changes, each module's contribution and the full bKAVA holder index.
func expectSettledReturns(
	t *testing.T, app *App, before, projected sdk.Context, pools swapReturns, saved savingsReturns,
	want bep3Snapshot, custody bkavaInventory,
) func(sdk.Context) {
	t.Helper()
	combined := expectWalletReturns(t, app, projected, pools, saved)
	swapAddr := app.accountKeeper.GetModuleAddress(swap.ModuleName)
	sender := app.accountKeeper.GetModuleAddress(savings.ModuleName)
	total := app.bankKeeper.GetAllBalances(before, sender).Add(app.bankKeeper.GetAllBalances(before, swapAddr)...)
	denoms := slices.Clone(legacyBEP3Denoms)
	for _, pair := range app.evmutilKeeper.GetParams(before).EnabledConversionPairs {
		if total.AmountOf(pair.Denom).IsPositive() && !slices.Contains(denoms, pair.Denom) {
			denoms = append(denoms, pair.Denom)
		}
	}
	postSwap := projectReturns(t, app, projected, swap.ModuleName, pools.wallets, denoms)
	require.Empty(t, app.bankKeeper.GetAllBalances(postSwap, swapAddr))
	onlySavings := expectWalletReturns(t, app, postSwap, swapReturns{}, saved)
	wallets := make(map[string]sdk.Coins, len(saved.wallets))
	for raw, coins := range saved.wallets {
		wallets[sdk.AccAddress(raw).String()] = coins
	}
	ref := projectReturns(t, app, postSwap, savings.ModuleName, wallets, denoms)
	require.Empty(t, app.bankKeeper.GetAllBalances(ref, sender))
	owners := readBKAVAOwners(t, app, ref, custody)
	projectHolderPermissions(app, owners)
	// The conversion contract and its escrow must remain unchanged. A
	// converted bKAVA denomination can also have a lower native supply.
	for i, denom := range legacyBEP3Denoms {
		c := readBEP3Conversion(t, app, ref, denom)
		require.Equal(t, want.conversions[i].bep3Backing, c.bep3Backing)
		want.conversions[i] = c
	}
	extra := make([]bep3Conversion, 0, len(denoms)-len(legacyBEP3Denoms))
	for _, denom := range denoms[len(legacyBEP3Denoms):] {
		c := readBEP3Conversion(t, app, ref, denom)
		backing := readBEP3Backing(t, app, before, denom)
		backing.bank = app.bankKeeper.GetSupply(projected, denom)
		require.Equal(t, backing, c.bep3Backing)
		extra = append(extra, c)
	}
	return func(ctx sdk.Context) {
		t.Helper()
		ctx = ctx.WithGasMeter(sdk.NewInfiniteGasMeter())
		require.Equal(t, want, replayBEP3(t, app, ctx, false))
		for _, c := range extra {
			require.Equal(t, c, readBEP3Conversion(t, app, ctx, c.bank.Denom))
		}
		require.Equal(t, app.bankKeeper.GetAllBalances(ref, sender), app.bankKeeper.GetAllBalances(ctx, sender))
		got, err := readBKAVACustody(app, ctx)
		require.NoError(t, err)
		// A final burn can erase every store record for this validator.
		// Keep the denomination in the index scan to catch stale holders.
		for denom, row := range custody.byDenom {
			if row.supply.IsZero() && row.delegated.IsZero() {
				got.row(denom)
			}
		}
		require.Equal(t, custody, got)
		require.Equal(t, owners, readBKAVAOwners(t, app, ctx, got))
		n, hash := combined(app, ctx)
		fmt.Printf("Combined returns height=%d receipts=%d receipts_sha256=%x\n", ctx.BlockHeight(), n, hash)
		n, hash = onlySavings(app, ctx)
		retained := app.savingsKeeper.GetSavingsModuleAccountBalances(ctx)
		fmt.Printf("Savings settlement height=%d receipts=%d receipts_sha256=%x retained=%q\n",
			ctx.BlockHeight(), n, hash, retained)
	}
}
