package app

import (
	"bytes"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"testing"

	sdkmath "cosmossdk.io/math"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/store/prefix"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	swapkeeper "github.com/kava-labs/kava/x/swap/keeper"
	"github.com/kava-labs/kava/x/swap/settlement"
	swap "github.com/kava-labs/kava/x/swap/types"
)

type swapInventory struct {
	bank   sdk.Coins
	pools  map[string]*swapPoolCustody
	owners map[string]swapRecipient
}

type swapPoolCustody struct {
	swap.PoolRecord
	positions   map[string]swapPosition
	owned       sdkmath.Int
	floored     sdk.Coins
	allocations []settlement.Allocation
}

type swapPosition struct {
	record swap.ShareRecord
	value  sdk.Coins
}

type swapRecipient struct {
	module           string
	blocked, missing bool
}

// readSwapCustody prices every position against the same opening reserves.
// A zero on either side prevents a normal withdrawal but does not erase shares.
func readSwapCustody(app *App, ctx sdk.Context) (swapInventory, error) {
	ctx, _ = ctx.CacheContext()
	addr := app.accountKeeper.GetModuleAddress(swap.ModuleAccountName)
	// GetModuleAccount creates the account when absent.
	account, ok := app.accountKeeper.GetAccount(ctx, addr).(auth.ModuleAccountI)
	if !ok || account.GetName() != swap.ModuleAccountName {
		return swapInventory{}, fmt.Errorf("missing swap module account")
	}
	inv := swapInventory{
		bank:   app.bankKeeper.GetAllBalances(ctx, addr),
		pools:  make(map[string]*swapPoolCustody),
		owners: make(map[string]swapRecipient),
	}
	store := ctx.KVStore(app.keys[swap.StoreKey])
	if err := inv.readPools(app, store); err != nil {
		return inv, err
	}
	if err := inv.readPositions(app, ctx, store); err != nil {
		return inv, err
	}
	for _, id := range slices.Sorted(maps.Keys(inv.pools)) {
		p := inv.pools[id]
		if !p.owned.Equal(p.TotalShares) {
			return inv, fmt.Errorf("pool %s: owners hold %s of %s shares", id, p.owned, p.TotalShares)
		}
	}
	if msg, broken := swapkeeper.AllInvariants(app.swapKeeper)(ctx); broken {
		return inv, fmt.Errorf("swap: %s", msg)
	}
	return inv, nil
}

// Check the keys as well as the values. A misplaced record can balance in
// aggregate while being unreachable by the keeper's point lookups.
func (inv swapInventory) readPools(app *App, store sdk.KVStore) error {
	pools := prefix.NewStore(store, swap.PoolKeyPrefix)
	it := pools.Iterator(nil, nil)
	defer it.Close()
	unassigned := inv.bank
	for ; it.Valid(); it.Next() {
		var p swap.PoolRecord
		if err := app.appCodec.Unmarshal(it.Value(), &p); err != nil {
			return fmt.Errorf("pool %q: %w", it.Key(), err)
		}
		if !bytes.Equal(it.Key(), swap.PoolKey(p.PoolID)) {
			return fmt.Errorf("pool key %q does not match %q", it.Key(), p.PoolID)
		}
		if p.TotalShares.IsNil() || p.ReservesA.Amount.IsNil() || p.ReservesB.Amount.IsNil() {
			return fmt.Errorf("pool %s: missing shares or reserves", p.PoolID)
		}
		if err := p.Validate(); err != nil {
			return fmt.Errorf("swap pool: %w", err)
		}
		var short bool
		unassigned, short = unassigned.SafeSub(p.Reserves()...)
		if short {
			return fmt.Errorf("insufficient swap custody at pool %s: remaining %s", p.PoolID, unassigned)
		}
		inv.pools[p.PoolID] = &swapPoolCustody{
			PoolRecord: p,
			positions:  make(map[string]swapPosition),
			owned:      sdk.ZeroInt(),
		}
	}
	if !unassigned.Empty() {
		return fmt.Errorf("unassigned swap custody: %s", unassigned)
	}
	return nil
}

func (inv swapInventory) readPositions(app *App, ctx sdk.Context, store sdk.KVStore) error {
	shares := prefix.NewStore(store, swap.DepositorPoolSharesPrefix)
	it := shares.Iterator(nil, nil)
	defer it.Close()
	for ; it.Valid(); it.Next() {
		var s swap.ShareRecord
		if err := app.appCodec.Unmarshal(it.Value(), &s); err != nil {
			return fmt.Errorf("share %x: %w", it.Key(), err)
		}
		if !bytes.Equal(it.Key(), swap.DepositorPoolSharesKey(s.Depositor, s.PoolID)) {
			return fmt.Errorf("share key %x does not match depositor and pool %s", it.Key(), s.PoolID)
		}
		if s.SharesOwned.IsNil() {
			return fmt.Errorf("pool %s: missing owner shares", s.PoolID)
		}
		if err := s.Validate(); err != nil {
			return fmt.Errorf("swap shares %x: %w", it.Key(), err)
		}
		if err := sdk.VerifyAddressFormat(s.Depositor); err != nil {
			return fmt.Errorf("pool %s depositor: %w", s.PoolID, err)
		}
		p := inv.pools[s.PoolID]
		if p == nil {
			return fmt.Errorf("shares for missing pool %s", s.PoolID)
		}
		if s.SharesOwned.GT(p.TotalShares.Sub(p.owned)) {
			return fmt.Errorf("pool %s: owner shares exceed total %s", p.PoolID, p.TotalShares)
		}
		owner := s.Depositor.String()
		if _, seen := inv.owners[owner]; !seen {
			acc := app.accountKeeper.GetAccount(ctx, s.Depositor)
			r := swapRecipient{blocked: app.bankKeeper.BlockedAddr(s.Depositor), missing: acc == nil}
			if mod, ok := acc.(auth.ModuleAccountI); ok {
				r.module = mod.GetName()
			}
			inv.owners[owner] = r
		}
		pool, err := swap.NewDenominatedPoolWithExistingShares(p.Reserves(), p.TotalShares)
		if err != nil {
			return fmt.Errorf("pool %s: %w", p.PoolID, err)
		}
		value := pool.ShareValue(s.SharesOwned)
		p.positions[owner] = swapPosition{record: s, value: value}
		p.owned = p.owned.Add(s.SharesOwned)
		p.floored = p.floored.Add(value...)
	}
	return nil
}

func mustReadSwapCustody(t *testing.T, app *App, ctx sdk.Context) swapInventory {
	t.Helper()
	inv, err := readSwapCustody(app, ctx)
	require.NoError(t, err)
	for _, id := range slices.Sorted(maps.Keys(inv.pools)) {
		p := inv.pools[id]
		p.allocations = checkSwapAllocation(t, p)
	}
	return inv
}

// Compare the proposed returns to the ordinary opening quotes. Include every
// owner, even if neither side would produce a Bank transfer.
func checkSwapAllocation(t *testing.T, p *swapPoolCustody) []settlement.Allocation {
	t.Helper()
	shares := make(swap.ShareRecords, 0, len(p.positions))
	for _, pos := range p.positions {
		shares = append(shares, pos.record)
	}
	rows, err := settlement.AllocatePool(p.PoolRecord, shares)
	require.NoError(t, err)
	require.Len(t, rows, len(shares))
	var allocated sdk.Coins
	reserves := p.Reserves()
	for i, row := range rows {
		if i > 0 {
			require.Negative(t, bytes.Compare(rows[i-1].Owner, row.Owner))
		}
		pos, found := p.positions[row.Owner.String()]
		require.True(t, found)
		require.Equal(t, p.PoolID, row.PoolID)
		require.Equal(t, pos.record.SharesOwned, row.Shares)
		require.Equal(t, p.ReservesA.Denom, row.AmountA.Denom)
		require.Equal(t, p.ReservesB.Denom, row.AmountB.Denom)
		for j, coin := range []sdk.Coin{row.AmountA, row.AmountB} {
			// Being strictly within one unit of the exact quota also rules
			// out rounding an integral entitlement up by one.
			exact := new(big.Int).Mul(reserves[j].Amount.BigInt(), row.Shares.BigInt())
			diff := new(big.Int).Mul(coin.Amount.BigInt(), p.TotalShares.BigInt())
			diff.Sub(diff, exact)
			require.Negative(t, diff.Abs(diff).Cmp(p.TotalShares.BigInt()), "%s %s", row.Owner, coin.Denom)
		}
		allocated = allocated.Add(row.AmountA, row.AmountB)
	}
	require.Equal(t, reserves, allocated)
	return rows
}

func TestSwapCustody(t *testing.T) {
	a := NewTestApp().InitializeFromGenesisStates()
	ctx := a.NewContext(false, tmproto.Header{Height: 2})
	k := a.swapKeeper
	a.accountKeeper.GetModuleAccount(ctx, swap.ModuleAccountName)
	empty := mustReadSwapCustody(t, &a.App, ctx)
	require.Empty(t, empty.pools)
	require.Empty(t, empty.owners)
	require.Empty(t, empty.bank)

	alice := sdk.AccAddress(bytes.Repeat([]byte{1}, 20))
	bob := sdk.AccAddress(bytes.Repeat([]byte{2}, 20))
	carol := sdk.AccAddress(bytes.Repeat([]byte{3}, 20))
	for _, owner := range []sdk.AccAddress{alice, bob, carol} {
		require.NoError(t, a.FundAccount(ctx, owner, sdk.NewCoins(ukava(1))))
	}
	hard := func(n int64) sdk.Coin { return sdk.NewInt64Coin("hard", n) }
	// Two small positions have positive HARD but less than one unit of USDX.
	p := swap.NewPoolRecord(sdk.NewCoins(hard(124_320), usdx(13)), sdk.NewInt(1_000))
	q := swap.NewPoolRecord(sdk.NewCoins(bnb(8), usdx(12)), sdk.NewInt(7))
	k.SetPool(ctx, p)
	k.SetPool(ctx, q)
	k.SetDepositorShares(ctx, swap.NewShareRecord(alice, p.PoolID, sdk.NewInt(31)))
	k.SetDepositorShares(ctx, swap.NewShareRecord(bob, p.PoolID, sdk.NewInt(10)))
	k.SetDepositorShares(ctx, swap.NewShareRecord(carol, p.PoolID, sdk.NewInt(959)))
	k.SetDepositorShares(ctx, swap.NewShareRecord(bob, q.PoolID, q.TotalShares))
	bank := sdk.NewCoins(bnb(8), hard(124_320), usdx(25))
	require.NoError(t, a.FundModuleAccount(ctx, swap.ModuleAccountName, bank))

	pools, shares := k.GetAllPools(ctx), k.GetAllDepositorShares(ctx)
	events := slices.Clone(ctx.EventManager().Events())
	inv := mustReadSwapCustody(t, &a.App, ctx)
	require.Equal(t, bank, inv.bank)
	require.Len(t, inv.pools, 2)
	require.Len(t, inv.owners, 3)
	require.Equal(t, swapRecipient{}, inv.owners[bob.String()])
	first := inv.pools[p.PoolID]
	require.Len(t, first.positions, 3)
	require.Equal(t, sdk.NewInt(31), first.positions[alice.String()].record.SharesOwned)
	require.Equal(t, sdk.NewCoins(hard(3853)), first.positions[alice.String()].value)
	require.Equal(t, sdk.NewCoins(hard(1243)), first.positions[bob.String()].value)
	require.Equal(t, sdk.NewCoins(hard(2), usdx(1)), p.Reserves().Sub(first.floored...))
	require.Equal(t, q.Reserves(), inv.pools[q.PoolID].positions[bob.String()].value)
	require.Equal(t, hard(3854), first.allocations[0].AmountA)
	require.Equal(t, usdx(0), first.allocations[0].AmountB)
	require.Equal(t, hard(1243), first.allocations[1].AmountA)
	require.Equal(t, usdx(0), first.allocations[1].AmountB)
	require.Equal(t, usdx(12), inv.pools[q.PoolID].allocations[0].AmountB)
	require.Equal(t, inv, mustReadSwapCustody(t, &a.App, ctx))
	require.Equal(t, pools, k.GetAllPools(ctx))
	require.Equal(t, shares, k.GetAllDepositorShares(ctx))
	require.Equal(t, bank, a.bankKeeper.GetAllBalances(ctx, a.accountKeeper.GetModuleAddress(swap.ModuleAccountName)))
	require.Equal(t, events, ctx.EventManager().Events())

	// An ownership change must be visible even if both pool totals and
	// the set of owners stay unchanged.
	other, _ := ctx.CacheContext()
	k.SetDepositorShares(other, swap.NewShareRecord(alice, p.PoolID, sdk.NewInt(10)))
	k.SetDepositorShares(other, swap.NewShareRecord(bob, p.PoolID, sdk.NewInt(31)))
	changed := mustReadSwapCustody(t, &a.App, other)
	require.NotEqual(t, inv, changed)
	require.NotEqual(t, first.allocations, changed.pools[p.PoolID].allocations)
	require.Equal(t, inv.pools[q.PoolID].allocations, changed.pools[q.PoolID].allocations)

	// After the large exit, neither remaining owner can withdraw independently.
	require.NoError(t, k.Withdraw(ctx, carol, sdk.NewInt(959), hard(1), usdx(1)))
	for _, owner := range []sdk.AccAddress{alice, bob} {
		owned := first.positions[owner.String()].record.SharesOwned
		require.ErrorIs(t, k.Withdraw(ctx, owner, owned, hard(1), usdx(1)), swap.ErrInsufficientLiquidity)
	}
	after := mustReadSwapCustody(t, &a.App, ctx)
	require.Equal(t, sdk.NewCoins(hard(5098), usdx(1)), after.pools[p.PoolID].Reserves())
	require.Len(t, after.pools[p.PoolID].positions, 2)
}

func TestSwapCustodyRecipients(t *testing.T) {
	a := NewTestApp().InitializeFromGenesisStates()
	ctx := a.NewContext(false, tmproto.Header{Height: 2})
	allowed := a.accountKeeper.GetModuleAccount(ctx, "community").GetAddress()
	blocked := a.accountKeeper.GetModuleAccount(ctx, "hard").GetAddress()
	absent := sdk.AccAddress(bytes.Repeat([]byte{42}, 20))
	// Each product of a large reserve and a large share count exceeds 256 bits.
	n := sdkmath.NewIntWithDecimal(1, 50)
	p := swap.NewPoolRecord(sdk.NewCoins(sdk.NewCoin("bnb", n), sdk.NewCoin("usdx", n)), n.MulRaw(2).AddRaw(1))
	require.NoError(t, a.FundModuleAccount(ctx, swap.ModuleAccountName, p.Reserves()))
	a.swapKeeper.SetPool(ctx, p)
	for _, owner := range []sdk.AccAddress{allowed, blocked} {
		a.swapKeeper.SetDepositorShares(ctx, swap.NewShareRecord(owner, p.PoolID, n))
	}
	a.swapKeeper.SetDepositorShares(ctx, swap.NewShareRecord(absent, p.PoolID, sdk.OneInt()))
	inv := mustReadSwapCustody(t, &a.App, ctx)
	require.Equal(t, swapRecipient{module: "community"}, inv.owners[allowed.String()])
	require.Equal(t, swapRecipient{module: "hard", blocked: true}, inv.owners[blocked.String()])
	require.Equal(t, swapRecipient{missing: true}, inv.owners[absent.String()])
	require.Nil(t, a.accountKeeper.GetAccount(ctx, absent))
	positions := inv.pools[p.PoolID].positions
	require.Empty(t, positions[absent.String()].value)
	require.Equal(t, n.QuoRaw(2).SubRaw(1), positions[allowed.String()].value.AmountOf("bnb"))
	require.Equal(t, sdk.NewCoins(bnb(2), usdx(2)), p.Reserves().Sub(inv.pools[p.PoolID].floored...))
}

func TestSwapCustodyRejectsInconsistentState(t *testing.T) {
	a := NewTestApp().InitializeFromGenesisStates()
	ctx := a.NewContext(false, tmproto.Header{Height: 2})
	k := a.swapKeeper
	owner := sdk.AccAddress(bytes.Repeat([]byte{1}, 20))
	p := swap.NewPoolRecord(sdk.NewCoins(bnb(7), usdx(13)), sdk.NewInt(10))
	s := swap.NewShareRecord(owner, p.PoolID, p.TotalShares)
	k.SetPool(ctx, p)
	k.SetDepositorShares(ctx, s)
	require.NoError(t, a.FundModuleAccount(ctx, swap.ModuleAccountName, p.Reserves()))
	for _, tc := range []struct {
		name, want string
		change     func(*testing.T, sdk.Context)
	}{
		{"missing account", "missing swap module account", func(_ *testing.T, c sdk.Context) {
			a.accountKeeper.RemoveAccount(c, a.accountKeeper.GetModuleAccount(c, swap.ModuleAccountName))
		}},
		{"short custody", "insufficient swap custody", func(t *testing.T, c sdk.Context) {
			err := a.bankKeeper.SendCoinsFromModuleToAccount(c, swap.ModuleAccountName, owner, sdk.NewCoins(usdx(1)))
			require.NoError(t, err)
		}},
		{"surplus", "unassigned swap custody: 1bnb", func(t *testing.T, c sdk.Context) {
			require.NoError(t, a.FundModuleAccount(c, swap.ModuleAccountName, sdk.NewCoins(bnb(1))))
		}},
		{"unexpected denomination", "unassigned swap custody: 1ukava", func(t *testing.T, c sdk.Context) {
			require.NoError(t, a.FundModuleAccount(c, swap.ModuleAccountName, sdk.NewCoins(ukava(1))))
		}},
		{"missing shares", "owners hold 0 of 10", func(_ *testing.T, c sdk.Context) {
			k.DeleteDepositorShares(c, owner, p.PoolID)
		}},
		{"too many shares", "owner shares exceed total", func(_ *testing.T, c sdk.Context) {
			k.SetDepositorShares(c, swap.NewShareRecord(owner, p.PoolID, sdk.NewInt(11)))
		}},
		{"orphan", "shares for missing pool", func(_ *testing.T, c sdk.Context) {
			k.SetDepositorShares(c, swap.NewShareRecord(owner, "bnb:ukava", sdk.OneInt()))
		}},
		{"zero shares", "invalid total shares", func(_ *testing.T, c sdk.Context) {
			k.SetDepositorShares_Raw(c, swap.NewShareRecord(owner, p.PoolID, sdk.ZeroInt()))
		}},
		{"wrong reserve", "does not match reserves", func(_ *testing.T, c sdk.Context) {
			bad := p
			bad.ReservesB = ukava(13)
			k.SetPool_Raw(c, bad)
		}},
		{"malformed pool", `pool "bnb:usdx"`, func(_ *testing.T, c sdk.Context) {
			store := prefix.NewStore(c.KVStore(a.keys[swap.StoreKey]), swap.PoolKeyPrefix)
			store.Set(swap.PoolKey(p.PoolID), []byte{0xff})
		}},
		{"misplaced pool", "pool key", func(_ *testing.T, c sdk.Context) {
			store := prefix.NewStore(c.KVStore(a.keys[swap.StoreKey]), swap.PoolKeyPrefix)
			store.Set([]byte("wrong"), a.appCodec.MustMarshal(&p))
		}},
		{"misplaced shares", "share key", func(_ *testing.T, c sdk.Context) {
			store := prefix.NewStore(c.KVStore(a.keys[swap.StoreKey]), swap.DepositorPoolSharesPrefix)
			store.Set([]byte("wrong"), a.appCodec.MustMarshal(&s))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache, _ := ctx.CacheContext()
			tc.change(t, cache)
			_, err := readSwapCustody(&a.App, cache)
			require.ErrorContains(t, err, tc.want)
		})
	}
}
