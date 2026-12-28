package v2_test

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	paramtypes "github.com/cosmos/cosmos-sdk/x/params/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	v1 "github.com/kava-labs/kava/x/bep3/internal/v1"
	v2 "github.com/kava-labs/kava/x/bep3/migrations/v2"
	"github.com/kava-labs/kava/x/bep3/types"
)

var (
	paramsKey = []byte("bep3/AssetParams")
	supplyKey = []byte("\x03bnb")
	clockKey  = []byte{4, 4}
)

type fixture struct {
	chain                app.TestApp
	ctx                  sdk.Context
	store, params        sdk.KVStore
	asset                v1.AssetParam
	supply               v1.AssetSupply
	swap                 v1.AtomicSwap
	id, primary, history []byte
}

func bnb(n int64) sdk.Coin { return sdk.NewInt64Coin("bnb", n) }

func setup(t *testing.T, chain app.TestApp, direction v1.SwapDirection) *fixture {
	t.Helper()
	ctx, _ := chain.NewContext(false, tmproto.Header{Height: 50}).CacheContext()
	f := &fixture{
		chain: chain, ctx: ctx, store: ctx.KVStore(chain.GetKVStoreKey(types.StoreKey)),
		params: ctx.KVStore(chain.GetKVStoreKey(paramtypes.StoreKey)),
	}
	ak := chain.GetAccountKeeper()
	acc := ak.GetModuleAccount(ctx, types.ModuleName).(*auth.ModuleAccount)
	acc.Permissions = []string{auth.Minter, auth.Burner}
	ak.SetModuleAccount(ctx, acc)

	deputy, owner := sdk.AccAddress("synthetic deputy key"), sdk.AccAddress("synthetic swap owner")
	f.asset = v1.AssetParam{
		Denom: "bnb", CoinID: 714, DeputyAddress: deputy, Active: true,
		SupplyLimit: v1.SupplyLimit{
			Limit: sdk.NewInt(1000), TimeLimited: true, TimeBasedLimit: sdk.NewInt(100), TimePeriod: time.Hour,
		},
		FixedFee: sdk.OneInt(), MinSwapAmount: sdk.OneInt(), MaxSwapAmount: sdk.NewInt(100),
		MinBlockLock: 2, MaxBlockLock: 100,
	}
	f.setAssets(f.asset)
	f.params.Set([]byte("bep30/AssetParams"), []byte("unrelated"))
	f.supply = v1.AssetSupply{
		IncomingSupply: bnb(0), OutgoingSupply: bnb(0), CurrentSupply: bnb(100),
		TimeLimitedCurrentSupply: bnb(20), TimeElapsed: time.Minute,
	}
	f.setSupply()
	clock, err := time.Unix(100, 0).UTC().MarshalBinary()
	require.NoError(t, err)
	f.store.Set(clockKey, clock)

	// Independent v1 primary and history keys. The remote sender was
	// lower-cased for the ID but stored with the original capitalization.
	from, to := owner, deputy
	id := "05812d9f120a2c123886ba7a40fb07fc033f8fbac95abddbd68e8f5cdd20e948"
	if direction == v1.SWAP_DIRECTION_INCOMING {
		from, to = deputy, owner
		id = "7ce58fc7841a6d04461aae882fa94e6e40624d11a819d671315930f57c1e48cf"
	}
	f.id, err = hex.DecodeString(id)
	require.NoError(t, err)
	f.primary = append([]byte{0}, f.id...)
	f.history = append(append([]byte{2}, sdk.Uint64ToBigEndian(86400+48)...), f.id...)
	f.swap = v1.AtomicSwap{
		Amount: sdk.NewCoins(bnb(7)), RandomNumberHash: bytes.Repeat([]byte{1}, 32), ExpireHeight: 55, Timestamp: 100,
		Sender: from, Recipient: to, SenderOtherChain: "RemoteSender", RecipientOtherChain: "recipient",
		Status: v1.SWAP_STATUS_COMPLETED, ClosedBlock: 48, CrossChain: true, Direction: direction,
	}
	f.setSwap()
	f.store.Set(f.history, f.id)
	return f
}

func (f *fixture) setAssets(assets ...v1.AssetParam) {
	f.params.Set(paramsKey, f.chain.LegacyAmino().MustMarshalJSON(v1.AssetParams(assets)))
}

func (f *fixture) setSupply() {
	f.store.Set(supplyKey, f.chain.AppCodec().MustMarshal(&f.supply))
}

func (f *fixture) setSwap() {
	f.store.Set(f.primary, f.chain.AppCodec().MustMarshal(&f.swap))
}

func (f *fixture) migrate() error {
	if err := v2.Migrate(f.ctx, f.store, f.params, f.chain.LegacyAmino(), f.chain.GetAccountKeeper()); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

func snapshot(t *testing.T, store sdk.KVStore) map[string][]byte {
	t.Helper()
	values := map[string][]byte{}
	it := store.Iterator(nil, nil)
	for ; it.Valid(); it.Next() {
		values[string(it.Key())] = bytes.Clone(it.Value())
	}
	require.NoError(t, it.Close())
	return values
}

func (f *fixture) reject(t *testing.T, want string) {
	t.Helper()
	store, params := snapshot(t, f.store), snapshot(t, f.params)
	ak := f.chain.GetAccountKeeper()
	addr := auth.NewModuleAddress(types.ModuleName)
	before := ak.GetAccount(f.ctx, addr)
	require.ErrorContains(t, f.migrate(), want)
	require.Equal(t, store, snapshot(t, f.store))
	require.Equal(t, params, snapshot(t, f.params))
	require.Equal(t, before, ak.GetAccount(f.ctx, addr))
}

func TestMigrateSwaps(t *testing.T) {
	chain := app.NewTestApp().InitializeFromGenesisStates()
	for _, direction := range []v1.SwapDirection{v1.SWAP_DIRECTION_INCOMING, v1.SWAP_DIRECTION_OUTGOING} {
		for _, status := range []v1.SwapStatus{
			v1.SWAP_STATUS_OPEN, v1.SWAP_STATUS_EXPIRED, v1.SWAP_STATUS_COMPLETED,
		} {
			t.Run(direction.String()+"/"+status.String(), func(t *testing.T) {
				f := setup(t, chain, direction)
				if status == v1.SWAP_STATUS_COMPLETED {
					inv, err := v2.Inspect(f.ctx.BlockHeight(), f.store, f.params, chain.LegacyAmino())
					require.NoError(t, err)
					require.Equal(t, 1, inv.Completed)
					require.Equal(t, []string{"bnb"}, inv.Active)
					require.Equal(t, sdk.NewCoins(bnb(100)), inv.Current)
					f.asset.Active = false
					f.setAssets(f.asset)
					require.NoError(t, f.migrate())
					require.Empty(t, snapshot(t, f.store))
					require.False(t, f.params.Has(paramsKey))
					require.Equal(t, "unrelated", string(f.params.Get([]byte("bep30/AssetParams"))))
					require.Empty(t, chain.GetAccountKeeper().GetModuleAccount(f.ctx, types.ModuleName).GetPermissions())
					return
				}
				f.store.Delete(f.history)
				f.swap.Status, f.swap.ClosedBlock = status, 0
				if status == v1.SWAP_STATUS_OPEN {
					f.store.Set(append(append([]byte{1}, sdk.Uint64ToBigEndian(55)...), f.id...), f.id)
				} else {
					f.swap.ExpireHeight = 45
				}
				f.setSwap()
				f.reject(t, "unsettled")
				// Even a perfectly reconciled, disabled swap is a claim or refund.
				f.asset.Active = false
				f.setAssets(f.asset)
				if direction == v1.SWAP_DIRECTION_INCOMING {
					f.supply.IncomingSupply = bnb(7)
				} else {
					f.supply.OutgoingSupply = bnb(7)
					require.NoError(t, chain.FundModuleAccount(f.ctx, types.ModuleName, f.swap.Amount))
				}
				f.setSupply()
				f.reject(t, "unsettled")
			})
		}
	}
}

func TestMigrateCompletedWithEmptyRemoteSender(t *testing.T) {
	chain := app.NewTestApp().InitializeFromGenesisStates()
	f := setup(t, chain, v1.SWAP_DIRECTION_OUTGOING)
	f.store.Delete(f.primary)
	f.store.Delete(f.history)
	f.swap.SenderOtherChain = ""
	id, err := hex.DecodeString("c0411efddbb703439fd59105f9aeee157c494588c3dcb77977e19e00dada7cdd")
	require.NoError(t, err)
	f.primary = append([]byte{0}, id...)
	f.setSwap()
	f.store.Set(append(append([]byte{2}, sdk.Uint64ToBigEndian(86400+48)...), id...), id)
	require.NoError(t, f.migrate())
	require.Empty(t, snapshot(t, f.store))
}

func TestMigrateRejectsInconsistentState(t *testing.T) {
	chain := app.NewTestApp().InitializeFromGenesisStates()
	for _, tc := range []struct {
		name, want string
		change     func(*fixture)
	}{
		{"incoming in transit", "pending supply", func(f *fixture) { f.supply.IncomingSupply = bnb(1); f.setSupply() }},
		{"outgoing in transit", "pending supply", func(f *fixture) { f.supply.OutgoingSupply = bnb(1); f.setSupply() }},
		{"missing supply", "missing supply", func(f *fixture) { f.store.Delete(supplyKey) }},
		{"unknown supply", "unexpected asset supply", func(f *fixture) {
			f.store.Set([]byte("\x03btcb"), f.store.Get(supplyKey))
		}},
		{"wrong supply denom", "invalid supply", func(f *fixture) {
			f.supply.CurrentSupply = sdk.NewInt64Coin("btcb", 1)
			f.setSupply()
		}},
		{"corrupt supply", "decode supply", func(f *fixture) { f.store.Set(supplyKey, []byte{255}) }},
		{"missing parameters", "missing or unexpected BEP3 parameters", func(f *fixture) { f.params.Delete(paramsKey) }},
		{"unexpected parameter", "missing or unexpected BEP3 parameters", func(f *fixture) {
			f.params.Set([]byte("bep3/Other"), []byte("1"))
		}},
		{"corrupt parameters", "invalid BEP3 parameters", func(f *fixture) { f.params.Set(paramsKey, []byte("[")) }},
		{"duplicate asset", "duplicate asset", func(f *fixture) { f.setAssets(f.asset, f.asset) }},
		{"bad asset", "invalid swap parameters", func(f *fixture) { f.asset.DeputyAddress = nil; f.setAssets(f.asset) }},
		{"bad limits", "supply limit", func(f *fixture) {
			f.asset.SupplyLimit.Limit = sdk.ZeroInt()
			f.setAssets(f.asset)
		}},
		{"wrong primary", "invalid swap ID", func(f *fixture) { f.swap.SenderOtherChain = "other"; f.setSwap() }},
		{"unknown asset", "invalid swap ID or asset", func(f *fixture) {
			f.swap.Amount = sdk.NewCoins(sdk.NewInt64Coin("btcb", 1))
			f.setSwap()
		}},
		{"invalid amount", "invalid completed swap", func(f *fixture) { f.swap.Amount = nil; f.setSwap() }},
		{"unknown status", "unknown swap status", func(f *fixture) { f.swap.Status = 7; f.setSwap() }},
		{"unknown direction", "invalid swap direction", func(f *fixture) { f.swap.Direction = 7; f.setSwap() }},
		{"future close", "close height", func(f *fixture) { f.swap.ClosedBlock = 51; f.setSwap() }},
		{"corrupt swap", "decode swap", func(f *fixture) { f.store.Set(f.primary, []byte{255}) }},
		{"missing index", "history index", func(f *fixture) { f.store.Delete(f.history) }},
		{"mismatched index", "history index", func(f *fixture) { f.store.Set(f.history, []byte("bad")) }},
		{"orphan history", "orphaned history", func(f *fixture) { f.store.Delete(f.primary) }},
		{"orphan expiry", "expiry index", func(f *fixture) { f.store.Set([]byte{1}, f.id) }},
		{"missing clock", "previous block time", func(f *fixture) { f.store.Delete(clockKey) }},
		{"wrong clock key", "time key", func(f *fixture) { f.store.Set([]byte{4}, f.store.Get(clockKey)) }},
		{"invalid clock", "previous block time", func(f *fixture) { f.store.Set(clockKey, []byte{255}) }},
		{"unknown key", "unknown BEP3 key", func(f *fixture) { f.store.Set([]byte{5}, f.id) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, chain, v1.SWAP_DIRECTION_OUTGOING)
			tc.change(f)
			f.reject(t, tc.want)
		})
	}
}

func TestMigrateModuleAccount(t *testing.T) {
	chain := app.NewTestApp().InitializeFromGenesisStates()
	ak := chain.GetAccountKeeper()
	for _, perms := range [][]string{nil, {auth.Burner}, {auth.Minter}, {auth.Minter, auth.Burner}} {
		f := setup(t, chain, v1.SWAP_DIRECTION_INCOMING)
		acc := ak.GetModuleAccount(f.ctx, types.ModuleName).(*auth.ModuleAccount)
		acc.Permissions = perms
		ak.SetModuleAccount(f.ctx, acc)
		require.NoError(t, f.migrate())
		acc.Permissions = nil
		require.Equal(t, acc, ak.GetAccount(f.ctx, acc.GetAddress()))
	}
	for _, bad := range []auth.AccountI{
		nil, auth.NewBaseAccountWithAddress(auth.NewModuleAddress(types.ModuleName)),
		auth.NewEmptyModuleAccount(types.ModuleName, auth.Staking),
	} {
		f := setup(t, chain, v1.SWAP_DIRECTION_OUTGOING)
		ak.RemoveAccount(f.ctx, ak.GetModuleAccount(f.ctx, types.ModuleName))
		if bad != nil {
			ak.SetAccount(f.ctx, bad)
		}
		f.reject(t, "BEP3")
	}
}
