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

	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	committee "github.com/kava-labs/kava/x/committee/types"
	"github.com/kava-labs/kava/x/swap/settlement"
	swap "github.com/kava-labs/kava/x/swap/types"
)

// Run against the actual upgrade input, then discard all state, events and
// gas. The ordinary replay still checks the untouched pools through restart.
func checkSwapSettlement(t *testing.T, app *App, ctx sdk.Context, opening swapInventory) {
	t.Helper()
	parentEvents := slices.Clone(ctx.EventManager().Events())
	before := ctx.WithGasMeter(sdk.NewInfiniteGasMeter()).WithBlockGasMeter(sdk.NewInfiniteGasMeter())
	require.Equal(t, opening, mustReadSwapCustody(t, app, before))
	after, _ := before.CacheContext()
	after = after.WithGasMeter(sdk.NewInfiniteGasMeter())
	// Measure both ordered steps. TotalAlloc is cumulative process-wide
	// allocation during this interval, not peak resident memory.
	var start, end runtime.MemStats
	runtime.ReadMemStats(&start)
	begin := time.Now()
	err := rehearseSwapSettlement(app, after)
	elapsed := time.Since(begin)
	runtime.ReadMemStats(&end)
	require.NoError(t, err)
	gas := after.GasMeter().GasConsumed()

	events := after.EventManager().Events()
	for len(events) > 0 && events[0].Type == committee.EventTypeProposalClose {
		events = events[1:]
	}
	// Match BaseApp.BeginBlock with the replay's default indexing policy.
	indexed := sdk.MarkEventsToIndex(events.ToABCIEvents(), nil)
	size := (&abci.ResponseBeginBlock{Events: indexed}).Size()
	sender := app.accountKeeper.GetModuleAddress(swap.ModuleAccountName)
	returns, positions, sends := checkSwapEvents(t, events, sender, opening)
	receipts, receiptHash := checkSwapBalances(t, app, before, after, opening, returns)
	closed := mustReadSwapCustody(t, app, after)
	require.Empty(t, closed.pools)
	require.Empty(t, closed.owners)
	require.Empty(t, closed.bank)
	require.Equal(t, app.swapKeeper.GetParams(before), app.swapKeeper.GetParams(after))
	for _, coin := range opening.bank {
		require.Equal(t, app.bankKeeper.GetSupply(before, coin.Denom), app.bankKeeper.GetSupply(after, coin.Denom))
	}
	checkSwapConversions(t, app, before, after, sender, returns)
	require.Equal(t, parentEvents, ctx.EventManager().Events())

	e := sha256.New()
	for _, event := range events {
		if event.Type == settlement.EventPositionSettled || event.Type == settlement.EventPoolSettled {
			fmt.Fprint(e, event.Type)
			for _, attr := range event.Attributes {
				fmt.Fprintf(e, "\t%s", attr.Value)
			}
			fmt.Fprintln(e)
		}
	}
	fmt.Printf("Swap settlement height=%d pools=%d owners=%d positions=%d sends=%d receipts=%d events=%d bytes=%d "+
		"combined_gas=%d combined_us=%d combined_allocated_bytes=%d events_sha256=%x receipts_sha256=%x\n",
		ctx.BlockHeight(), len(opening.pools), len(returns), positions, sends, receipts, len(events), size,
		gas, elapsed.Microseconds(), end.TotalAlloc-start.TotalAlloc, e.Sum(nil), receiptHash)
}

func checkSwapBalances(
	t *testing.T, app *App, before, after sdk.Context, opening swapInventory, returns map[string]sdk.Coins,
) (int, []byte) {
	t.Helper()
	require.Len(t, returns, len(opening.owners))
	h := sha256.New()
	var receipts int
	for _, owner := range slices.Sorted(maps.Keys(opening.owners)) {
		addr, err := sdk.AccAddressFromBech32(owner)
		require.NoError(t, err)
		require.Equal(t, app.accountKeeper.GetAccount(before, addr), app.accountKeeper.GetAccount(after, addr))
		balance := app.bankKeeper.GetAllBalances(before, addr)
		delta, negative := app.bankKeeper.GetAllBalances(after, addr).SafeSub(balance...)
		require.False(t, negative, "balance decreased for %s", owner)
		require.Equal(t, returns[owner], delta, "unexpected Bank change for %s", owner)
		for _, coin := range delta {
			fmt.Fprintf(h, "%s\t%s\t%s\n", owner, coin.Denom, coin.Amount)
			receipts++
		}
	}
	return receipts, h.Sum(nil)
}

// Match the complete sequence, including each Bank send immediately before
// its position event. Accumulate the expected net change for each wallet.
func checkSwapEvents(
	t *testing.T, events sdk.Events, sender sdk.AccAddress, opening swapInventory,
) (map[string]sdk.Coins, int, int) {
	t.Helper()
	expect := func(want sdk.Event) {
		t.Helper()
		require.NotEmpty(t, events)
		require.Equal(t, want, events[0])
		events = events[1:]
	}
	wallets := make(map[string]sdk.Coins)
	var positions, sends int
	for _, id := range slices.Sorted(maps.Keys(opening.pools)) {
		p := opening.pools[id]
		for _, row := range p.allocations {
			owner := row.Owner.String()
			coins := sdk.NewCoins(row.AmountA, row.AmountB)
			wallets[owner] = wallets[owner].Add(coins...)
			if !coins.Empty() {
				expect(bank.NewCoinSpentEvent(sender, coins))
				expect(bank.NewCoinReceivedEvent(row.Owner, coins))
				expect(sdk.NewEvent(bank.EventTypeTransfer, sdk.NewAttribute(bank.AttributeKeyRecipient, owner),
					sdk.NewAttribute(sdk.AttributeKeySender, sender.String()),
					sdk.NewAttribute(sdk.AttributeKeyAmount, coins.String())))
				expect(sdk.NewEvent(sdk.EventTypeMessage, sdk.NewAttribute(sdk.AttributeKeySender, sender.String())))
				sends++
			}
			expect(sdk.NewEvent(settlement.EventPositionSettled,
				sdk.NewAttribute("pool_id", id), sdk.NewAttribute("owner", owner),
				sdk.NewAttribute("shares", row.Shares.String()), sdk.NewAttribute("amount_a", row.AmountA.String()),
				sdk.NewAttribute("amount_b", row.AmountB.String())))
			positions++
		}
		expect(sdk.NewEvent(settlement.EventPoolSettled,
			sdk.NewAttribute("pool_id", id), sdk.NewAttribute("sender", sender.String()),
			sdk.NewAttribute("reserve_a", p.ReservesA.String()), sdk.NewAttribute("reserve_b", p.ReservesB.String()),
			sdk.NewAttribute("total_shares", p.TotalShares.String()),
			sdk.NewAttribute("positions", strconv.Itoa(len(p.positions)))))
	}
	require.Empty(t, events)
	return wallets, positions, sends
}

// The four conversion pairs keep their backing and contract storage. The
// native holder index must reflect only the exact Swap transfers.
func checkSwapConversions(
	t *testing.T, app *App, before, after sdk.Context, sender sdk.AccAddress, returns map[string]sdk.Coins,
) {
	t.Helper()
	for _, denom := range legacyBEP3Denoms {
		backing := readBEP3Backing(t, app, before, denom)
		require.Equal(t, backing, readBEP3Backing(t, app, after, denom), denom)
		want := make(map[string]sdkmath.Int)
		visitBEP3Balances(t, app, before, backing.bank, func(address string, balance sdk.Coin) {
			_, seen := want[address]
			require.False(t, seen, "duplicate %s holder %s", denom, address)
			want[address] = balance.Amount
		})
		delete(want, sender.String())
		for address, coins := range returns {
			if change := coins.AmountOf(denom); change.IsPositive() {
				if current, found := want[address]; found {
					change = change.Add(current)
				}
				want[address] = change
			}
		}
		visitBEP3Balances(t, app, after, backing.bank, func(address string, balance sdk.Coin) {
			require.Equal(t, want[address], balance.Amount, "%s at %s", denom, address)
			delete(want, address)
		})
		require.Empty(t, want, denom)
	}
}
