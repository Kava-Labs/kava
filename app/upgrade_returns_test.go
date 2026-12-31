package app

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/auth/vesting/exported"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	community "github.com/kava-labs/kava/x/community/types"
	"github.com/kava-labs/kava/x/earn/settlement"
	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

type savingsReturns struct {
	wallets                  map[string]sdk.Coins // raw address bytes
	events, residuals        sdk.Events
	positions, direct, sends int
}

// Reconstruct all expected events from the independently read opening records.
// A positive payment emits four Bank events immediately before its receipt.
func expectedSavingsReturns(app *App, before sdk.Context, inv earnInventory) savingsReturns {
	sender := app.accountKeeper.GetModuleAddress(savings.ModuleName)
	depositor := app.accountKeeper.GetModuleAddress(earn.ModuleName)
	r := savingsReturns{wallets: make(map[string]sdk.Coins)}
	emit := func(event sdk.Event) { r.events = append(r.events, event) }
	attr := sdk.NewAttribute
	transfer := func(owner sdk.AccAddress, coins sdk.Coins) sdk.Events {
		return sdk.Events{
			bank.NewCoinSpentEvent(sender, coins), bank.NewCoinReceivedEvent(owner, coins),
			sdk.NewEvent(bank.EventTypeTransfer, attr("recipient", owner.String()),
				attr("sender", sender.String()), attr("amount", coins.String())),
			sdk.NewEvent(sdk.EventTypeMessage, attr("sender", sender.String())),
		}
	}
	send := func(owner sdk.AccAddress, coins sdk.Coins) {
		r.wallets[string(owner)] = r.wallets[string(owner)].Add(coins...)
		if coins.Empty() {
			return
		}
		r.events = append(r.events, transfer(owner, coins)...)
		r.sends++
	}
	for _, denom := range slices.Sorted(maps.Keys(inv.allocations)) {
		v := inv.vaults[denom]
		for _, row := range inv.allocations[denom] {
			send(row.Owner, sdk.NewCoins(row.Amount))
			emit(sdk.NewEvent(settlement.EventPositionSettled, attr("owner", row.Owner.String()),
				attr("shares", row.Shares.Amount.String()), attr("amount", row.Amount.String())))
			r.positions++
		}
		emit(sdk.NewEvent(settlement.EventVaultSettled, attr("sender", sender.String()),
			attr("depositor", depositor.String()), attr("assets", inv.saved.AmountOf(denom).String()+denom),
			attr("total_shares", v.shares.String()), attr("positions", strconv.Itoa(v.owners))))
	}
	for _, d := range app.savingsKeeper.GetAllDeposits(before) {
		if d.Depositor.Equals(depositor) {
			continue
		}
		send(d.Depositor, d.Amount)
		emit(sdk.NewEvent(settlement.EventDepositSettled, attr("sender", sender.String()),
			attr("depositor", d.Depositor.String()), attr("amount", d.Amount.String())))
		r.direct++
	}
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleName)
	pool := app.accountKeeper.GetModuleAddress(community.ModuleName)
	for _, coin := range inv.unmatched {
		coins := sdk.NewCoins(coin)
		if isBKAVADenom(coin.Denom) {
			r.residuals = append(r.residuals, transfer(backer, coins)...)
			r.residuals = append(r.residuals, bank.NewCoinSpentEvent(backer, coins), bank.NewCoinBurnEvent(backer, coins))
		} else {
			r.residuals = append(r.residuals, transfer(pool, coins)...)
			r.residuals = append(r.residuals, sdk.NewEvent(savingsResidualTransferred,
				attr("sender", sender.String()), attr("depositor", depositor.String()),
				attr("recipient", pool.String()), attr("amount", coin.String())))
		}
	}
	return r
}

func (r savingsReturns) checkEvents(t *testing.T, events []abci.Event, upgrading bool) (int, []abci.Event, int) {
	t.Helper()
	// Wallet payments end with a receipt. Migrations may emit other
	// events before the first residual transfer.
	receipts := []string{settlement.EventPositionSettled, settlement.EventVaultSettled, settlement.EventDepositSettled}
	end := 0
	for i, event := range events {
		if slices.Contains(receipts, event.Type) {
			end = i + 1
		}
	}
	start, credits := checkSettlementEvents(t, events[:end], upgrading, savings.ModuleName,
		sdk.MarkEventsToIndex(r.events.ToABCIEvents(), nil), append(receipts, savingsResidualTransferred)...)
	residual, _ := checkSettlementEvents(t, events[end:], upgrading, savings.ModuleName,
		sdk.MarkEventsToIndex(r.residuals.ToABCIEvents(), nil), savingsResidualTransferred)
	if residual >= 0 {
		residual += end
	}
	return start, credits, residual
}

// Return the start and contents of the contiguous settlement sequence in
// BeginBlock. A zero return may start with a receipt instead of a Bank event.
func checkSettlementEvents(
	t *testing.T, events []abci.Event, upgrading bool, module string, want []abci.Event, receipts ...string,
) (int, []abci.Event) {
	t.Helper()
	sender := auth.NewModuleAddress(module).String()
	belongs := func(e abci.Event) bool {
		switch e.Type {
		case bank.EventTypeCoinSpent:
			a, ok := sdk.Event(e).GetAttribute(bank.AttributeKeySpender)
			return ok && a.Value == sender
		case bank.EventTypeTransfer, sdk.EventTypeMessage:
			a, ok := sdk.Event(e).GetAttribute(sdk.AttributeKeySender)
			return ok && a.Value == sender
		}
		return slices.Contains(receipts, e.Type)
	}
	start := slices.IndexFunc(events, belongs)
	if !upgrading || len(want) == 0 {
		require.Equal(t, -1, start, "unexpected %s settlement", module)
		return -1, nil
	}
	require.GreaterOrEqual(t, start, 0, "missing %s settlement", module)
	end := start + len(want)
	require.LessOrEqual(t, end, len(events))
	for i, expected := range want {
		require.Equal(t, expected, events[start+i], "%s event %d", module, i)
	}
	require.False(t, slices.ContainsFunc(events[end:], belongs), "extra %s settlement", module)
	return start, events[start:end]
}

// Snapshot accounts and balances before the upgrade. A wallet may receive
// the same asset from multiple pools, a vault and a direct deposit. Check
// the entire change once per wallet, including owners with zero returns.
func expectWalletReturns(
	t *testing.T, app *App, before sdk.Context, pools swapReturns, saved savingsReturns,
) func(*App, sdk.Context) (int, []byte) {
	t.Helper()
	credits := make(map[string]sdk.Coins, len(saved.wallets)+len(pools.wallets))
	maps.Copy(credits, saved.wallets)
	for owner, coins := range pools.wallets {
		addr, err := sdk.AccAddressFromBech32(owner)
		require.NoError(t, err)
		credits[string(addr)] = credits[string(addr)].Add(coins...)
	}
	type wallet struct {
		account       auth.AccountI
		start, credit sdk.Coins
	}
	wallets := make([]wallet, 0, len(credits))
	for _, raw := range slices.Sorted(maps.Keys(credits)) {
		addr := sdk.AccAddress(raw)
		account := app.accountKeeper.GetAccount(before, addr)
		require.NotNil(t, account)
		require.Equal(t, addr, account.GetAddress())
		wallets = append(wallets, wallet{account, app.bankKeeper.GetAllBalances(before, addr), credits[raw]})
	}
	return func(app *App, after sdk.Context) (int, []byte) {
		t.Helper()
		h := sha256.New()
		var count int
		for _, w := range wallets {
			addr := w.account.GetAddress()
			require.Equal(t, w.account, app.accountKeeper.GetAccount(after, addr))
			delta, negative := app.bankKeeper.GetAllBalances(after, addr).SafeSub(w.start...)
			require.False(t, negative, "balance decreased for %s", addr)
			require.Equal(t, w.credit, delta, "unexpected payment to %s", addr)
			if vesting, ok := w.account.(exported.VestingAccount); ok {
				// Compare at the same time even when a vesting period
				// ends between the opening snapshot and the payout.
				locked := vesting.LockedCoins(after.BlockTime())
				require.Equal(t, locked, app.bankKeeper.LockedCoins(after, addr))
				spendable := w.start.Sub(locked...).Add(w.credit...)
				require.Equal(t, spendable, app.bankKeeper.SpendableCoins(after, addr))
			}
			for _, coin := range delta {
				fmt.Fprintf(h, "%s\t%s\t%s\n", addr, coin.Denom, coin.Amount)
				count++
			}
		}
		return count, h.Sum(nil)
	}
}
