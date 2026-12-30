//go:build upgrade_replay && rocksdb

package app

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"testing"

	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/x/swap/settlement"
	swap "github.com/kava-labs/kava/x/swap/types"
)

// Build a second ledger using one net credit per owner in a discarded
// cache. Only the native holder index of each conversion pair can change.
func expectSwapSettlement(
	t *testing.T, app *App, before sdk.Context, opening swapInventory,
	returns swapReturns, want bep3Snapshot,
) func(sdk.Context) {
	t.Helper()
	before = before.WithGasMeter(sdk.NewInfiniteGasMeter())
	ref, _ := before.CacheContext()
	for _, owner := range slices.Sorted(maps.Keys(returns.wallets)) {
		coins := returns.wallets[owner]
		if coins.Empty() {
			continue
		}
		addr, err := sdk.AccAddressFromBech32(owner)
		require.NoError(t, err)
		require.NoError(t, app.bankKeeper.SendCoinsFromModuleToAccount(ref, swap.ModuleName, addr, coins))
	}
	sender := app.accountKeeper.GetModuleAddress(swap.ModuleName)
	require.Empty(t, app.bankKeeper.GetAllBalances(ref, sender))
	checkSwapConversions(t, app, before, ref, sender, returns.wallets)
	for i, denom := range legacyBEP3Denoms {
		c := readBEP3Conversion(t, app, ref, denom)
		require.Equal(t, want.conversions[i].bep3Backing, c.bep3Backing)
		want.conversions[i] = c
	}

	return func(ctx sdk.Context) {
		t.Helper()
		ctx = ctx.WithGasMeter(sdk.NewInfiniteGasMeter())
		requireSwapRetired(t, app, ctx)
		require.Equal(t, app.accountKeeper.GetAccount(before, sender), app.accountKeeper.GetAccount(ctx, sender))
		for _, coin := range opening.bank {
			require.Equal(t, app.bankKeeper.GetSupply(before, coin.Denom), app.bankKeeper.GetSupply(ctx, coin.Denom))
		}
		receipts, hash := checkSwapBalances(t, app, before, ctx, opening, returns.wallets)
		require.Equal(t, want, replayBEP3(t, app, ctx, false), "BEP3 at %d", ctx.BlockHeight())
		fmt.Printf("Swap settlement height=%d pools=%d owners=%d positions=%d sends=%d receipts=%d receipts_sha256=%x\n",
			ctx.BlockHeight(), len(opening.pools), len(returns.wallets), returns.positions, returns.sends, receipts, hash)
	}
}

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
