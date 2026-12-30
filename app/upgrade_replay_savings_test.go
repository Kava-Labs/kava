//go:build upgrade_replay && rocksdb

package app

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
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
	result := checkSavingsEvents(t, app, before, opening, events)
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

type savingsReturns struct {
	wallets                  map[string]sdk.Coins // raw address bytes
	positions, direct, sends int
}

// Reconstruct all expected events from the independently read opening records.
// A positive payment emits four Bank events immediately before its receipt.
func checkSavingsEvents(
	t *testing.T, app *App, before sdk.Context, inv earnInventory, events sdk.Events,
) savingsReturns {
	t.Helper()
	sender := app.accountKeeper.GetModuleAddress(savings.ModuleName)
	depositor := app.accountKeeper.GetModuleAddress(earn.ModuleName)
	r := savingsReturns{wallets: make(map[string]sdk.Coins)}
	i := 0
	next := func(want sdk.Event) {
		t.Helper()
		require.Less(t, i, len(events))
		require.Equal(t, want, events[i], "Savings event %d", i)
		i++
	}
	attr := sdk.NewAttribute
	send := func(owner sdk.AccAddress, coins sdk.Coins) {
		r.wallets[string(owner)] = r.wallets[string(owner)].Add(coins...)
		if coins.Empty() {
			return
		}
		next(bank.NewCoinSpentEvent(sender, coins))
		next(bank.NewCoinReceivedEvent(owner, coins))
		next(sdk.NewEvent(bank.EventTypeTransfer, attr("recipient", owner.String()),
			attr("sender", sender.String()), attr("amount", coins.String())))
		next(sdk.NewEvent(sdk.EventTypeMessage, attr("sender", sender.String())))
		r.sends++
	}
	for _, denom := range slices.Sorted(maps.Keys(inv.allocations)) {
		v := inv.vaults[denom]
		for _, row := range inv.allocations[denom] {
			send(row.Owner, sdk.NewCoins(row.Amount))
			next(sdk.NewEvent(settlement.EventPositionSettled, attr("owner", row.Owner.String()),
				attr("shares", row.Shares.Amount.String()), attr("amount", row.Amount.String())))
			r.positions++
		}
		next(sdk.NewEvent(settlement.EventVaultSettled, attr("sender", sender.String()),
			attr("depositor", depositor.String()), attr("assets", inv.saved.AmountOf(denom).String()+denom),
			attr("total_shares", v.shares.String()), attr("positions", strconv.Itoa(v.owners))))
	}
	for _, d := range app.savingsKeeper.GetAllDeposits(before) {
		if d.Depositor.Equals(depositor) {
			continue
		}
		send(d.Depositor, d.Amount)
		next(sdk.NewEvent(settlement.EventDepositSettled, attr("sender", sender.String()),
			attr("depositor", d.Depositor.String()), attr("amount", d.Amount.String())))
		r.direct++
	}
	require.Len(t, events, i)
	return r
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
	h := sha256.New()
	var receipts int
	wallets := make(map[string]sdk.Coins)
	for _, raw := range slices.Sorted(maps.Keys(r.wallets)) {
		addr := sdk.AccAddress(raw)
		coins := r.wallets[raw]
		require.Equal(t, app.accountKeeper.GetAccount(before, addr), app.accountKeeper.GetAccount(after, addr))
		start := app.bankKeeper.GetAllBalances(before, addr)
		delta, negative := app.bankKeeper.GetAllBalances(after, addr).SafeSub(start...)
		require.False(t, negative)
		require.Equal(t, coins, delta, "unexpected payment to %s", addr)
		if !coins.Empty() {
			require.NoError(t, app.bankKeeper.SendCoinsFromModuleToAccount(ref, savings.ModuleName, addr, coins))
		}
		for _, coin := range delta {
			fmt.Fprintf(h, "%s\t%s\t%s\n", addr, coin.Denom, coin.Amount)
			receipts++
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
	return receipts, h.Sum(nil)
}
