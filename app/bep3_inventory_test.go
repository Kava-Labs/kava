package app

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/store/prefix"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	bep3types "github.com/kava-labs/kava/x/bep3/types"
)

// An expired swap is still refundable. Completed swaps are retained for
// a fixed number of blocks and no longer contribute to either pending supply or escrow.
type bep3Swaps struct {
	open, expired, completed sdk.Coins
}

func (s bep3Swaps) pending() sdk.Coins {
	return s.open.Add(s.expired...)
}

type bep3Inventory struct {
	params             bep3types.Params
	supplies           bep3types.AssetSupplies
	incoming, outgoing bep3Swaps
	escrow             sdk.Coins
}

// Check readiness separately from consistency. A perfectly reconciled swap
// can still have an outstanding claim or refund.
func (inv bep3Inventory) ready() error {
	for _, asset := range inv.params.AssetParams {
		if asset.Active {
			return fmt.Errorf("active BEP3 asset %s", asset.Denom)
		}
	}
	if in, out := inv.incoming.pending(), inv.outgoing.pending(); !in.Empty() || !out.Empty() {
		return fmt.Errorf("pending BEP3 swaps: incoming %s, outgoing %s", in, out)
	}
	return nil
}

func readBEP3Inventory(app *App, ctx sdk.Context) (bep3Inventory, error) {
	store := ctx.KVStore(app.keys[bep3types.StoreKey])
	inv := bep3Inventory{
		params: app.bep3Keeper.GetParams(ctx),
		escrow: app.bankKeeper.GetAllBalances(ctx, authtypes.NewModuleAddress(bep3types.ModuleName)),
	}
	if err := inv.params.Validate(); err != nil {
		return inv, fmt.Errorf("BEP3 assets: %w", err)
	}

	// Iterate the actual keys too. A keeper lookup by configured denomination
	// alone would miss orphaned supply records and mismatched primary keys.
	assets := make(map[string]bool)
	for _, asset := range inv.params.AssetParams {
		assets[asset.Denom] = true
	}
	supplies := prefix.NewStore(store, bep3types.AssetSupplyPrefix).Iterator(nil, nil)
	defer supplies.Close()
	for ; supplies.Valid(); supplies.Next() {
		var supply bep3types.AssetSupply
		if err := app.appCodec.Unmarshal(supplies.Value(), &supply); err != nil {
			return inv, fmt.Errorf("BEP3 supply %q: %w", supplies.Key(), err)
		}
		if err := supply.Validate(); err != nil {
			return inv, fmt.Errorf("BEP3 supply %q: %w", supplies.Key(), err)
		}
		denom := supply.GetDenom()
		if string(supplies.Key()) != denom || !assets[denom] {
			return inv, fmt.Errorf("unexpected BEP3 supply %s at key %q", denom, supplies.Key())
		}
		if supply.OutgoingSupply.Amount.GT(supply.CurrentSupply.Amount) {
			return inv, fmt.Errorf("BEP3 outgoing supply exceeds current supply for %s", denom)
		}
		inv.supplies = append(inv.supplies, supply)
	}
	if len(inv.supplies) != len(assets) {
		return inv, fmt.Errorf("missing BEP3 supply: %d records for %d assets", len(inv.supplies), len(assets))
	}

	if err := inv.readSwaps(app, ctx, assets); err != nil {
		return inv, err
	}
	incoming, outgoing := inv.incoming.pending(), inv.outgoing.pending()
	for _, supply := range inv.supplies {
		denom := supply.GetDenom()
		if !supply.IncomingSupply.Amount.Equal(incoming.AmountOf(denom)) ||
			!supply.OutgoingSupply.Amount.Equal(outgoing.AmountOf(denom)) {
			return inv, fmt.Errorf("BEP3 pending supply mismatch for %s: stored %s/%s, swaps %s/%s",
				denom, supply.IncomingSupply, supply.OutgoingSupply, incoming, outgoing)
		}
	}
	// Incoming swaps mint only on claim. Only outgoing swaps hold coins.
	if !inv.escrow.IsEqual(outgoing) {
		return inv, fmt.Errorf("BEP3 escrow %s does not match outgoing swaps %s", inv.escrow, outgoing)
	}
	return inv, nil
}

func (inv *bep3Inventory) readSwaps(app *App, ctx sdk.Context, assets map[string]bool) error {
	store := ctx.KVStore(app.keys[bep3types.StoreKey])
	expiry := prefix.NewStore(store, bep3types.AtomicSwapByBlockPrefix)
	history := prefix.NewStore(store, bep3types.AtomicSwapLongtermStoragePrefix)
	var open, completed int
	swaps := prefix.NewStore(store, bep3types.AtomicSwapKeyPrefix).Iterator(nil, nil)
	defer swaps.Close()
	for ; swaps.Valid(); swaps.Next() {
		var swap bep3types.AtomicSwap
		if err := app.appCodec.Unmarshal(swaps.Value(), &swap); err != nil {
			return fmt.Errorf("BEP3 swap %X: %w", swaps.Key(), err)
		}
		if err := swap.Validate(); err != nil {
			return fmt.Errorf("BEP3 swap %X: %w", swaps.Key(), err)
		}
		id := swap.GetSwapID()
		if !bytes.Equal(swaps.Key(), id) || len(swap.Amount) != 1 || !assets[swap.Amount[0].Denom] ||
			!swap.Direction.IsValid() || !swap.Status.IsValid() {
			return fmt.Errorf("invalid BEP3 swap at key %X", swaps.Key())
		}

		totals := &inv.incoming
		if swap.Direction == bep3types.SWAP_DIRECTION_OUTGOING {
			totals = &inv.outgoing
		}
		switch swap.Status {
		case bep3types.SWAP_STATUS_OPEN:
			if !bytes.Equal(expiry.Get(bep3types.GetAtomicSwapByHeightKey(swap.ExpireHeight, id)), id) {
				return fmt.Errorf("wrong BEP3 expiry index for %X", id)
			}
			open++
			totals.open = totals.open.Add(swap.Amount...)
		case bep3types.SWAP_STATUS_EXPIRED:
			totals.expired = totals.expired.Add(swap.Amount...)
		case bep3types.SWAP_STATUS_COMPLETED:
			if swap.ClosedBlock <= 0 || swap.ClosedBlock > ctx.BlockHeight() {
				return fmt.Errorf("invalid BEP3 close height for %X", id)
			}
			deletionHeight := uint64(swap.ClosedBlock) + bep3types.DefaultLongtermStorageDuration
			if !bytes.Equal(history.Get(bep3types.GetAtomicSwapByHeightKey(deletionHeight, id)), id) {
				return fmt.Errorf("wrong BEP3 history index for %X", id)
			}
			completed++
			totals.completed = totals.completed.Add(swap.Amount...)
		}
	}

	// Every expected key and value was verified above. Any extra entry,
	// including an index for an expired or deleted swap, is an orphan.
	if bep3IndexSize(expiry) != open || bep3IndexSize(history) != completed {
		return fmt.Errorf("orphaned BEP3 swap index")
	}
	return nil
}

func bep3IndexSize(store prefix.Store) int {
	it := store.Iterator(nil, nil)
	defer it.Close()
	n := 0
	for ; it.Valid(); it.Next() {
		n++
	}
	return n
}

func TestBEP3Inventory(t *testing.T) {
	testApp := NewTestApp().InitializeFromGenesisStates()
	app := &testApp.App
	ctx := app.NewContext(true, tmproto.Header{Height: 50, ChainID: TestChainId})
	k := app.bep3Keeper
	inv, err := readBEP3Inventory(app, ctx)
	require.NoError(t, err)
	require.NoError(t, inv.ready())

	coin := func(n int64) sdk.Coin { return sdk.NewInt64Coin("bnb", n) }
	deputy := sdk.AccAddress("synthetic deputy key")
	user := sdk.AccAddress("synthetic swap owner")
	asset := bep3types.NewAssetParam("bnb", 0, bep3types.SupplyLimit{
		Limit: sdk.NewInt(1000), TimeLimited: true, TimeBasedLimit: sdk.NewInt(100), TimePeriod: time.Hour,
	}, false, deputy, sdk.OneInt(), sdk.OneInt(), sdk.NewInt(100), 2, 100)
	k.SetParams(ctx, bep3types.NewParams([]bep3types.AssetParam{asset}))
	supply := bep3types.NewAssetSupply(coin(0), coin(0), coin(100), coin(20), time.Minute)
	k.SetAssetSupply(ctx, supply, "bnb")

	swap := func(direction bep3types.SwapDirection, status bep3types.SwapStatus) bep3types.AtomicSwap {
		from, to := user, deputy
		if direction == bep3types.SWAP_DIRECTION_INCOMING {
			from, to = deputy, user
		}
		height, closed := uint64(45), int64(0)
		if status == bep3types.SWAP_STATUS_OPEN {
			height = 60
		}
		if status == bep3types.SWAP_STATUS_COMPLETED {
			closed = 48
		}
		hash := bytes.Repeat([]byte{1}, bep3types.RandomNumberHashLength)
		return bep3types.NewAtomicSwap(sdk.NewCoins(coin(7)), hash, height, 100,
			from, to, "sender", "receiver", closed, status, true, direction)
	}
	t.Run("inactive with historical supply", func(t *testing.T) {
		got, err := readBEP3Inventory(app, ctx)
		require.NoError(t, err)
		require.NoError(t, got.ready())
		require.Equal(t, bep3types.AssetSupplies{supply}, got.supplies)
		require.Empty(t, got.escrow)
	})
	t.Run("active without swaps", func(t *testing.T) {
		c, _ := ctx.CacheContext()
		active := asset
		active.Active = true
		k.SetAsset(c, active)
		got, err := readBEP3Inventory(app, c)
		require.NoError(t, err)
		require.ErrorContains(t, got.ready(), "active BEP3 asset")
	})

	directions := []bep3types.SwapDirection{bep3types.SWAP_DIRECTION_INCOMING, bep3types.SWAP_DIRECTION_OUTGOING}
	statuses := []bep3types.SwapStatus{
		bep3types.SWAP_STATUS_OPEN, bep3types.SWAP_STATUS_EXPIRED, bep3types.SWAP_STATUS_COMPLETED,
	}
	for _, direction := range directions {
		for _, status := range statuses {
			t.Run(direction.String()+"/"+status.String(), func(t *testing.T) {
				c, _ := ctx.CacheContext()
				s := swap(direction, status)
				k.SetAtomicSwap(c, s)
				if status == bep3types.SWAP_STATUS_COMPLETED {
					_, err := readBEP3Inventory(app, c)
					require.ErrorContains(t, err, "history index")
					k.InsertIntoLongtermStorage(c, s)
					got, err := readBEP3Inventory(app, c)
					require.NoError(t, err)
					require.NoError(t, got.ready())
					if direction == bep3types.SWAP_DIRECTION_OUTGOING {
						require.Equal(t, s.Amount, got.outgoing.completed)
					} else {
						require.Equal(t, s.Amount, got.incoming.completed)
					}
					return
				}
				if status == bep3types.SWAP_STATUS_OPEN {
					_, err := readBEP3Inventory(app, c)
					require.ErrorContains(t, err, "expiry index")
					k.InsertIntoByBlockIndex(c, s)
				}
				_, err := readBEP3Inventory(app, c)
				require.ErrorContains(t, err, "pending supply mismatch")
				record := supply
				if direction == bep3types.SWAP_DIRECTION_INCOMING {
					record.IncomingSupply = s.Amount[0]
				} else {
					record.OutgoingSupply = s.Amount[0]
					k.SetAssetSupply(c, record, "bnb")
					_, err = readBEP3Inventory(app, c)
					require.ErrorContains(t, err, "escrow")
					require.NoError(t, testApp.FundModuleAccount(c, bep3types.ModuleName, s.Amount))
				}
				k.SetAssetSupply(c, record, "bnb")
				got, err := readBEP3Inventory(app, c)
				require.NoError(t, err)
				require.ErrorContains(t, got.ready(), "pending BEP3 swaps")
				require.Equal(t, record.IncomingSupply.Amount, got.incoming.pending().AmountOf("bnb"))
				require.Equal(t, record.OutgoingSupply.Amount, got.outgoing.pending().AmountOf("bnb"))
				require.True(t, got.escrow.IsEqual(got.outgoing.pending()))
				if status == bep3types.SWAP_STATUS_EXPIRED {
					require.NoError(t, k.RefundAtomicSwap(c, deputy, s.GetSwapID()))
					require.Equal(t, record.OutgoingSupply, app.bankKeeper.GetBalance(c, user, "bnb"))
					refunded, err := readBEP3Inventory(app, c)
					require.NoError(t, err)
					require.NoError(t, refunded.ready())
				}
			})
		}
	}
	t.Run("foreign funds", func(t *testing.T) {
		c, _ := ctx.CacheContext()
		require.NoError(t, testApp.FundModuleAccount(c, bep3types.ModuleName, sdk.NewCoins(sdk.NewInt64Coin("ukava", 1))))
		_, err := readBEP3Inventory(app, c)
		require.ErrorContains(t, err, "escrow")
	})
	for _, tc := range []struct {
		name, want string
		change     func(sdk.Context)
	}{
		{"missing supply", "missing BEP3 supply", func(c sdk.Context) {
			prefix.NewStore(c.KVStore(app.keys[bep3types.StoreKey]), bep3types.AssetSupplyPrefix).Delete([]byte("bnb"))
		}},
		{"incorrect supply key", "unexpected BEP3 supply", func(c sdk.Context) { k.SetAssetSupply(c, supply, "btcb") }},
		{"orphan supply", "unexpected BEP3 supply", func(c sdk.Context) { k.CreateNewAssetSupply(c, "btcb") }},
		{"pending without swaps", "pending supply mismatch", func(c sdk.Context) {
			bad := supply
			bad.IncomingSupply = coin(1)
			k.SetAssetSupply(c, bad, "bnb")
		}},
		{"outgoing exceeds historical supply", "exceeds current supply", func(c sdk.Context) {
			bad := supply
			bad.OutgoingSupply = coin(101)
			k.SetAssetSupply(c, bad, "bnb")
		}},
		{"unknown denom", "invalid BEP3 swap", func(c sdk.Context) {
			s := swap(bep3types.SWAP_DIRECTION_INCOMING, bep3types.SWAP_STATUS_EXPIRED)
			s.Amount = sdk.NewCoins(sdk.NewInt64Coin("btcb", 1))
			k.SetAtomicSwap(c, s)
		}},
		{"wrong expiry height", "expiry index", func(c sdk.Context) {
			s := swap(bep3types.SWAP_DIRECTION_INCOMING, bep3types.SWAP_STATUS_OPEN)
			k.SetAtomicSwap(c, s)
			s.ExpireHeight++
			k.InsertIntoByBlockIndex(c, s)
		}},
		{"wrong history value", "history index", func(c sdk.Context) {
			s := swap(bep3types.SWAP_DIRECTION_OUTGOING, bep3types.SWAP_STATUS_COMPLETED)
			k.SetAtomicSwap(c, s)
			store := prefix.NewStore(c.KVStore(app.keys[bep3types.StoreKey]), bep3types.AtomicSwapLongtermStoragePrefix)
			store.Set(bep3types.GetAtomicSwapByHeightKey(48+bep3types.DefaultLongtermStorageDuration, s.GetSwapID()),
				[]byte("different ID"))
		}},
		{"orphan expiry", "orphaned BEP3 swap index", func(c sdk.Context) {
			k.InsertIntoByBlockIndex(c, swap(bep3types.SWAP_DIRECTION_INCOMING, bep3types.SWAP_STATUS_OPEN))
		}},
		{"orphan history", "orphaned BEP3 swap index", func(c sdk.Context) {
			k.InsertIntoLongtermStorage(c, swap(bep3types.SWAP_DIRECTION_OUTGOING, bep3types.SWAP_STATUS_COMPLETED))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := ctx.CacheContext()
			tc.change(c)
			_, err := readBEP3Inventory(app, c)
			require.ErrorContains(t, err, tc.want)
		})
	}
}
