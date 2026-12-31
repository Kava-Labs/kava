//go:build upgrade_replay && rocksdb

package app

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/x/earn/settlement"
	earn "github.com/kava-labs/kava/x/earn/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

// Settle against the actual upgrade input in a disposable branch. Use
// post-Swap balances as the baseline since a wallet can own both positions.
// The ordinary upgrade still checks the original custody through restart.
func checkSavingsTrial(t *testing.T, app *App, ctx sdk.Context, from module.VersionMap, opening earnInventory) {
	t.Helper()
	parent := slices.Clone(ctx.EventManager().Events())
	before, _ := ctx.WithGasMeter(sdk.NewInfiniteGasMeter()).WithBlockGasMeter(sdk.NewInfiniteGasMeter()).CacheContext()
	require.NoError(t, beforeSavings(app, before, from))
	require.Equal(t, opening, mustReadEarnCustody(t, app, before))
	after, _ := before.CacheContext()
	after = after.WithGasMeter(sdk.NewInfiniteGasMeter())
	var start, end runtime.MemStats
	runtime.ReadMemStats(&start)
	begin := time.Now()
	err := savingsSettlement(app).Settle(after, opening.unmatched)
	elapsed := time.Since(begin)
	runtime.ReadMemStats(&end)
	require.NoError(t, err)
	gas := after.GasMeter().GasConsumed()
	events := after.EventManager().Events()
	result := expectedSavingsReturns(app, before, opening)
	require.Len(t, events, len(result.events))
	for i, want := range result.events {
		require.Equal(t, want, events[i], "Savings event %d", i)
	}
	checkSavingsRecords(t, app, before, after, opening)
	count, hash := result.checkBalances(t, app, before, after, opening.bank)
	indexed := sdk.MarkEventsToIndex(events.ToABCIEvents(), nil)
	size := (&abci.ResponseBeginBlock{Events: indexed}).Size()
	retained := sha256.New()
	for _, coin := range app.savingsKeeper.GetSavingsModuleAccountBalances(after) {
		fmt.Fprintln(retained, coin)
	}
	require.Equal(t, parent, ctx.EventManager().Events())
	fmt.Printf("Savings trial height=%d vaults=%d positions=%d direct=%d sends=%d receipts=%d events=%d bytes=%d "+
		"events_sha256=%x receipts_sha256=%x retained_sha256=%x gas=%d elapsed_us=%d allocated_bytes=%d\n",
		ctx.BlockHeight(), len(opening.allocations), result.positions, result.direct, result.sends, count, len(events), size,
		savingsEventHash(events), hash, retained.Sum(nil), gas, elapsed.Microseconds(), end.TotalAlloc-start.TotalAlloc)
}

func savingsEventHash(events sdk.Events) []byte {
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
	return h.Sum(nil)
}

func checkSavingsRecords(t *testing.T, app *App, before, after sdk.Context, opening earnInventory) {
	t.Helper()
	checkSavingsInvariants(t, app, after)
	left := mustReadEarnCustody(t, app, after)
	require.Equal(t, opening.unmatched.String(), left.bank.String())
	require.Equal(t, opening.unmatched.String(), left.saved.String())
	require.Empty(t, left.direct)
	require.Empty(t, left.allocations)
	require.Equal(t, opening.earnBank, left.earnBank)
	require.Equal(t, app.earnKeeper.GetParams(before), app.earnKeeper.GetParams(after))
	addr := app.accountKeeper.GetModuleAddress(earn.ModuleName)
	lent, ok := app.hardKeeper.GetDeposit(before, addr)
	actual, found := app.hardKeeper.GetDeposit(after, addr)
	require.Equal(t, ok, found)
	require.Equal(t, lent, actual)
	// Filtering the original records checks the identity of every remaining
	// owner and the exact shares within mixed records, not only HARD totals.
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
		require.Equal(t, app.bankKeeper.GetSupply(before, c.Denom), app.bankKeeper.GetSupply(after, c.Denom))
	}
}

// Build a separate balance reference with one net transfer per owner.
// Compare the full bKAVA holder index and Liquid delegations by validator.
func (r savingsReturns) checkBalances(
	t *testing.T, app *App, before, after sdk.Context, balances sdk.Coins,
) (int, []byte) {
	t.Helper()
	ref, _ := before.CacheContext()
	receipts, hash := expectWalletReturns(t, app, before, swapReturns{}, r)(app, after)
	wallets := make(map[string]sdk.Coins)
	for _, raw := range slices.Sorted(maps.Keys(r.wallets)) {
		addr := sdk.AccAddress(raw)
		coins := r.wallets[raw]
		if !coins.Empty() {
			require.NoError(t, app.bankKeeper.SendCoinsFromModuleToAccount(ref, savings.ModuleName, addr, coins))
		}
		wallets[addr.String()] = coins
	}
	sender := app.accountKeeper.GetModuleAddress(savings.ModuleName)
	require.Equal(t, app.bankKeeper.GetAllBalances(ref, sender), app.bankKeeper.GetAllBalances(after, sender))
	denoms := slices.Clone(legacyBEP3Denoms)
	for _, pair := range app.evmutilKeeper.GetParams(before).EnabledConversionPairs {
		if balances.AmountOf(pair.Denom).IsPositive() && !slices.Contains(denoms, pair.Denom) {
			denoms = append(denoms, pair.Denom)
		}
	}
	checkConversionReturns(t, app, before, after, sender, wallets, denoms)
	old, err := readBKAVACustody(app, before)
	require.NoError(t, err)
	now, err := readBKAVACustody(app, after)
	require.NoError(t, err)
	require.Len(t, now.byDenom, len(old.byDenom))
	for _, denom := range slices.Sorted(maps.Keys(old.byDenom)) {
		want, got := old.byDenom[denom], now.byDenom[denom]
		require.NotNil(t, got)
		require.Equal(t, want.delegated, got.delegated)
		require.Equal(t, want.supply, got.supply)
	}
	require.Equal(t, readBKAVAOwners(t, app, ref, old), readBKAVAOwners(t, app, after, now))
	return receipts, hash
}
