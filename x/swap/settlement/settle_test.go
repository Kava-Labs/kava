package settlement_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/swap/keeper"
	"github.com/kava-labs/kava/x/swap/settlement"
	"github.com/kava-labs/kava/x/swap/types"
)

// Two pools in reverse order. The first owner holds shares in both pools.
// HARD/USDX has a tie, a one-sided payment and an entirely zero return.
func setupSettlement(t *testing.T) (app.TestApp, sdk.Context, types.ShareRecords) {
	t.Helper()
	a := app.NewTestApp().InitializeFromGenesisStates()
	ctx := a.NewContext(false, tmproto.Header{Height: 2, Time: time.Unix(100, 0)})
	k := a.GetSwapKeeper()
	p, shares := poolAndShares(1, 2, 1, 1, 1)
	k.SetPool(ctx, p)
	for _, s := range slices.Backward(shares) {
		require.NoError(t, a.FundAccount(ctx, s.Depositor, sdk.NewCoins(sdk.NewInt64Coin("hard", 5))))
		k.SetDepositorShares(ctx, s)
	}
	q := types.NewPoolRecord(sdk.NewCoins(sdk.NewInt64Coin("bnb", 9), sdk.NewInt64Coin("usdx", 4)), sdk.NewInt(7))
	k.SetPool(ctx, q)
	k.SetDepositorShares(ctx, types.NewShareRecord(shares[0].Depositor, q.PoolID, q.TotalShares))
	require.NoError(t, a.FundModuleAccount(ctx, types.ModuleAccountName, p.Reserves().Add(q.Reserves()...)))
	return a, ctx.WithEventManager(sdk.NewEventManager()), shares
}

func TestSettlePools(t *testing.T) {
	a, ctx, shares := setupSettlement(t)
	ak, bk, k := a.GetAccountKeeper(), a.GetBankKeeper(), a.GetSwapKeeper()
	first := shares[0].Depositor
	original := sdk.NewCoins(sdk.NewInt64Coin("hard", 5))
	base := ak.GetAccount(ctx, first).(*auth.BaseAccount)
	locked := vesting.NewPeriodicVestingAccount(base, original, ctx.BlockTime().Unix(),
		vesting.Periods{{Length: 3600, Amount: original}})
	ak.SetAccount(ctx, locked)
	sender := ak.GetModuleAddress(types.ModuleAccountName)
	params := k.GetParams(ctx)
	settle := func() error {
		return settlement.SettlePools(ctx, a.GetKVStoreKey(types.StoreKey), a.AppCodec(), ak, bk)
	}
	require.NoError(t, settle())
	require.Equal(t, locked, ak.GetAccount(ctx, first))
	require.Equal(t, "9bnb,1hard,5usdx", bk.SpendableCoins(ctx, first).String())
	require.Equal(t, "9bnb,6hard,5usdx", bk.GetAllBalances(ctx, first).String())
	require.Equal(t, "5hard,1usdx", bk.GetAllBalances(ctx, shares[1].Depositor).String())
	require.Equal(t, original, bk.GetAllBalances(ctx, shares[2].Depositor))
	require.Empty(t, bk.GetAllBalances(ctx, sender))
	require.Empty(t, k.GetAllPools(ctx))
	require.Empty(t, k.GetAllDepositorShares(ctx))
	require.Equal(t, params, k.GetParams(ctx))
	msg, broken := keeper.AllInvariants(k)(ctx)
	require.False(t, broken, msg)

	// Include transfers in the sequence to pair each one with its receipt.
	var events sdk.Events
	for _, ev := range ctx.EventManager().Events() {
		switch ev.Type {
		case bank.EventTypeTransfer, "swap_position_settled", "swap_pool_settled":
			events = append(events, ev)
		}
	}
	transfer := func(i int, coins string) sdk.Event {
		return sdk.NewEvent("transfer", sdk.NewAttribute("recipient", shares[i].Depositor.String()),
			sdk.NewAttribute("sender", sender.String()), sdk.NewAttribute("amount", coins))
	}
	position := func(id string, i int, owned, a, b string) sdk.Event {
		return sdk.NewEvent("swap_position_settled", sdk.NewAttribute("pool_id", id),
			sdk.NewAttribute("owner", shares[i].Depositor.String()), sdk.NewAttribute("shares", owned),
			sdk.NewAttribute("amount_a", a), sdk.NewAttribute("amount_b", b))
	}
	summary := func(id, a, b, total, count string) sdk.Event {
		return sdk.NewEvent("swap_pool_settled", sdk.NewAttribute("pool_id", id),
			sdk.NewAttribute("sender", sender.String()), sdk.NewAttribute("reserve_a", a),
			sdk.NewAttribute("reserve_b", b), sdk.NewAttribute("total_shares", total),
			sdk.NewAttribute("positions", count))
	}
	require.Equal(t, sdk.Events{
		transfer(0, "9bnb,4usdx"), position("bnb:usdx", 0, "7", "9bnb", "4usdx"),
		summary("bnb:usdx", "9bnb", "4usdx", "7", "1"),
		transfer(0, "1hard,1usdx"), position("hard:usdx", 0, "1", "1hard", "1usdx"),
		transfer(1, "1usdx"), position("hard:usdx", 1, "1", "0hard", "1usdx"),
		position("hard:usdx", 2, "1", "0hard", "0usdx"),
		summary("hard:usdx", "1hard", "2usdx", "3", "3"),
	}, events)
	before := snapshot(t, a, ctx)
	allEvents := slices.Clone(ctx.EventManager().Events())
	require.NoError(t, settle())
	require.Equal(t, before, snapshot(t, a, ctx))
	require.Equal(t, allEvents, ctx.EventManager().Events())
}

// Snapshot raw keys so tests also detect partial deletes, account creation,
// and changes to Bank supply or the denom index.
func snapshot(t *testing.T, a app.TestApp, ctx sdk.Context) map[string]map[string][]byte {
	t.Helper()
	result := make(map[string]map[string][]byte)
	for _, name := range []string{types.StoreKey, auth.StoreKey, bank.StoreKey} {
		items := make(map[string][]byte)
		it := ctx.KVStore(a.GetKVStoreKey(name)).Iterator(nil, nil)
		for ; it.Valid(); it.Next() {
			items[string(it.Key())] = bytes.Clone(it.Value())
		}
		require.NoError(t, it.Close())
		result[name] = items
	}
	return result
}

type testBank struct {
	settlement.BankKeeper
	blocked    sdk.AccAddress
	locked     bool
	sends      int
	afterThird func(sdk.Context) error
}

func (b *testBank) BlockedAddr(addr sdk.AccAddress) bool {
	return b.blocked.Equals(addr) || b.BankKeeper.BlockedAddr(addr)
}

func (b *testBank) SpendableCoins(ctx sdk.Context, addr sdk.AccAddress) sdk.Coins {
	if b.locked {
		return nil
	}
	return b.BankKeeper.SpendableCoins(ctx, addr)
}

func (b *testBank) SendCoinsFromModuleToAccount(ctx sdk.Context, from string, to sdk.AccAddress, amt sdk.Coins) error {
	b.sends++
	if err := b.BankKeeper.SendCoinsFromModuleToAccount(ctx, from, to, amt); err != nil {
		return fmt.Errorf("test send: %w", err)
	}
	if b.sends == 3 && b.afterThird != nil {
		return b.afterThird(ctx)
	}
	return nil
}

func TestSettlePoolsRollback(t *testing.T) {
	a, parent, shares := setupSettlement(t)
	k, ak := a.GetSwapKeeper(), a.GetAccountKeeper()
	key := a.GetKVStoreKey(types.StoreKey)
	zero := shares[2]
	community := ak.GetModuleAccount(parent, "community").GetAddress()
	require.False(t, a.GetBankKeeper().BlockedAddr(community))
	misplaced := func(ctx sdk.Context, prefix []byte, value []byte) {
		ctx.KVStore(key).Set(slices.Concat(prefix, []byte("wrong")), value)
	}
	removeSupply := func(ctx sdk.Context) {
		ctx.KVStore(a.GetKVStoreKey(bank.StoreKey)).Delete(slices.Concat(bank.SupplyKey, []byte("bnb")))
	}
	for _, tc := range []struct {
		name, want string
		sends      int
		change     func(sdk.Context, *testBank)
	}{
		{"unknown key", "unexpected swap key", 0, func(ctx sdk.Context, _ *testBank) {
			ctx.KVStore(key).Set([]byte{3}, []byte{1})
		}},
		{"bad pool", "swap pool key", 0, func(ctx sdk.Context, _ *testBank) {
			misplaced(ctx, types.PoolKeyPrefix, []byte{0xff})
		}},
		{"bad share", "swap share key", 0, func(ctx sdk.Context, _ *testBank) {
			misplaced(ctx, types.DepositorPoolSharesPrefix, []byte{0xff})
		}},
		{"pool key mismatch", "does not match", 0, func(ctx sdk.Context, _ *testBank) {
			p, _ := k.GetPool(ctx, zero.PoolID)
			misplaced(ctx, types.PoolKeyPrefix, a.AppCodec().MustMarshal(&p))
		}},
		{"share key mismatch", "does not match", 0, func(ctx sdk.Context, _ *testBank) {
			misplaced(ctx, types.DepositorPoolSharesPrefix, a.AppCodec().MustMarshal(&zero))
		}},
		{"orphan share", "missing swap pool", 0, func(ctx sdk.Context, _ *testBank) {
			k.DeletePool(ctx, zero.PoolID)
		}},
		{"missing shares", "unaccounted", 0, func(ctx sdk.Context, _ *testBank) {
			k.DeleteDepositorShares(ctx, zero.Depositor, zero.PoolID)
		}},
		{"excess shares", "invalid shares", 0, func(ctx sdk.Context, _ *testBank) {
			k.SetDepositorShares(ctx, types.NewShareRecord(zero.Depositor, zero.PoolID, sdk.NewInt(2)))
		}},
		{"insufficient funds", "insufficient", 0, func(ctx sdk.Context, _ *testBank) {
			p, _ := k.GetPool(ctx, zero.PoolID)
			p.ReservesA = p.ReservesA.AddAmount(sdk.OneInt())
			k.SetPool(ctx, p)
		}},
		{"surplus funds", "unassigned", 0, func(ctx sdk.Context, _ *testBank) {
			p, _ := k.GetPool(ctx, zero.PoolID)
			p.ReservesB = p.ReservesB.SubAmount(sdk.OneInt())
			k.SetPool(ctx, p)
		}},
		{"missing swap account", "swap module account", 0, func(ctx sdk.Context, _ *testBank) {
			ak.RemoveAccount(ctx, ak.GetModuleAccount(ctx, types.ModuleAccountName))
		}},
		{"locked funds", "spendable", 0, func(_ sdk.Context, b *testBank) { b.locked = true }},
		{"missing supply", "exceeds supply", 0, func(ctx sdk.Context, _ *testBank) { removeSupply(ctx) }},
		{"missing zero owner", "missing owner", 0, func(ctx sdk.Context, _ *testBank) {
			ak.RemoveAccount(ctx, ak.GetAccount(ctx, zero.Depositor))
		}},
		{"mismatched owner", "mismatched owner", 0, func(ctx sdk.Context, _ *testBank) {
			store := ctx.KVStore(a.GetKVStoreKey(auth.StoreKey))
			store.Set(auth.AddressStoreKey(zero.Depositor), store.Get(auth.AddressStoreKey(shares[0].Depositor)))
		}},
		{"blocked zero owner", "blocked owner", 0, func(_ sdk.Context, b *testBank) { b.blocked = zero.Depositor }},
		{"unblocked module", "module owner", 0, func(ctx sdk.Context, _ *testBank) {
			k.DeleteDepositorShares(ctx, zero.Depositor, zero.PoolID)
			k.SetDepositorShares(ctx, types.NewShareRecord(community, zero.PoolID, zero.SharesOwned))
		}},
		{"third send fails", "injected send failure", 3, func(_ sdk.Context, b *testBank) {
			b.afterThird = func(sdk.Context) error { return errors.New("injected send failure") }
		}},
		{"record remains", "remains after settlement", 3, func(_ sdk.Context, b *testBank) {
			b.afterThird = func(ctx sdk.Context) error {
				misplaced(ctx, types.PoolKeyPrefix, []byte{1})
				return nil
			}
		}},
		{"balance remains", "balance remaining", 3, func(_ sdk.Context, b *testBank) {
			b.afterThird = func(ctx sdk.Context) error {
				coins := sdk.NewCoins(sdk.NewInt64Coin("bnb", 1))
				return a.GetBankKeeper().SendCoinsFromAccountToModule(ctx, shares[0].Depositor, types.ModuleAccountName, coins)
			}
		}},
		{"supply changed", "supply of bnb changed", 3, func(_ sdk.Context, b *testBank) {
			b.afterThird = func(ctx sdk.Context) error {
				removeSupply(ctx)
				return nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := parent.CacheContext()
			b := &testBank{BankKeeper: a.GetBankKeeper()}
			tc.change(ctx, b)
			ctx.EventManager().EmitEvent(sdk.NewEvent("earlier"))
			events := slices.Clone(ctx.EventManager().Events())
			before := snapshot(t, a, ctx)
			err := settlement.SettlePools(ctx, key, a.AppCodec(), ak, b)
			require.ErrorContains(t, err, tc.want)
			require.Equal(t, tc.sends, b.sends)
			require.Equal(t, before, snapshot(t, a, ctx))
			require.Equal(t, events, ctx.EventManager().Events())
		})
	}
}
