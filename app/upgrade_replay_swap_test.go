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

	"github.com/kava-labs/kava/x/swap/settlement"
	swap "github.com/kava-labs/kava/x/swap/types"
)

func logSwapEvents(height int64, events []abci.Event) {
	size := (&abci.ResponseBeginBlock{Events: events}).Size()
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
	fmt.Printf("Swap events height=%d count=%d bytes=%d events_sha256=%x\n", height, len(events), size, e.Sum(nil))
}

// Deduct independently calculated Savings credits for owners who also
// held LP shares. Preserve the per-Swap receipt digest across upgrades.
func checkSwapSettlement(
	t *testing.T, app *App, before, after sdk.Context, opening swapInventory, returns swapReturns, saved savingsReturns,
) {
	t.Helper()
	requireSwapRetired(t, app, after)
	sender := app.accountKeeper.GetModuleAddress(swap.ModuleName)
	require.Equal(t, app.accountKeeper.GetAccount(before, sender), app.accountKeeper.GetAccount(after, sender))
	for _, coin := range opening.bank {
		require.Equal(t, app.bankKeeper.GetSupply(before, coin.Denom), app.bankKeeper.GetSupply(after, coin.Denom))
	}
	require.Len(t, returns.wallets, len(opening.owners))
	h := sha256.New()
	var receipts int
	for _, owner := range slices.Sorted(maps.Keys(opening.owners)) {
		addr, err := sdk.AccAddressFromBech32(owner)
		require.NoError(t, err)
		require.Equal(t, app.accountKeeper.GetAccount(before, addr), app.accountKeeper.GetAccount(after, addr))
		balance := app.bankKeeper.GetAllBalances(before, addr).Add(saved.wallets[string(addr)]...)
		delta, negative := app.bankKeeper.GetAllBalances(after, addr).SafeSub(balance...)
		require.False(t, negative, "balance decreased for %s", owner)
		require.Equal(t, returns.wallets[owner], delta, "unexpected Bank change for %s", owner)
		for _, coin := range delta {
			fmt.Fprintf(h, "%s\t%s\t%s\n", owner, coin.Denom, coin.Amount)
			receipts++
		}
	}
	fmt.Printf("Swap settlement height=%d pools=%d owners=%d positions=%d sends=%d receipts=%d receipts_sha256=%x\n",
		after.BlockHeight(), len(opening.pools), len(returns.wallets), returns.positions, returns.sends, receipts, h.Sum(nil))
}
