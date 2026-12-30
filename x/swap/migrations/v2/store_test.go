package v2_test

import (
	"testing"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	v2 "github.com/kava-labs/kava/x/swap/migrations/v2"
	"github.com/kava-labs/kava/x/swap/types"
)

func TestMigrate(t *testing.T) {
	a := app.NewTestApp().InitializeFromGenesisStates()
	parent := a.NewContext(false, tmproto.Header{Height: 2})
	ak, bk := a.GetAccountKeeper(), a.GetBankKeeper()
	key, paramKey := a.GetKVStoreKey(types.StoreKey), a.GetKVStoreKey(params.StoreKey)
	fee, pools := []byte("swap/SwapFee"), []byte("swap/AllowedPools")
	other := []byte("swap2/SwapFee")
	for _, tc := range []struct {
		name, want string
		change     func(sdk.Context)
	}{
		{"pool", "unsettled Swap records", func(c sdk.Context) {
			c.KVStore(key).Set([]byte{1}, []byte("pool"))
		}},
		{"shares", "unsettled Swap records", func(c sdk.Context) {
			c.KVStore(key).Set([]byte{2}, []byte("shares"))
		}},
		{"balance", "unsettled Swap balance", func(c sdk.Context) {
			require.NoError(t, a.FundModuleAccount(c, types.ModuleName, sdk.NewCoins(sdk.NewInt64Coin("ukava", 1))))
		}},
		{"permission", "invalid Swap module account", func(c sdk.Context) {
			acc := ak.GetModuleAccount(c, types.ModuleName).(*auth.ModuleAccount)
			acc.Permissions = []string{auth.Minter}
			ak.SetModuleAccount(c, acc)
		}},
		{"missing account", "missing or invalid Swap module account", func(c sdk.Context) {
			ak.RemoveAccount(c, ak.GetModuleAccount(c, types.ModuleName))
		}},
		{"unknown parameter", "unexpected Swap parameter", func(c sdk.Context) {
			c.KVStore(paramKey).Set([]byte("swap/Unknown"), []byte("unknown"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := parent.CacheContext()
			store, ps := ctx.KVStore(key), ctx.KVStore(paramKey)
			tc.change(ctx)
			require.ErrorContains(t, v2.CheckVersion(ctx, 2, store, ps, ak, bk), tc.want)
			ps.Set(fee, []byte("0"))
			ps.Set(pools, []byte("[]"))
			require.ErrorContains(t, v2.Migrate(ctx, store, ps, ak, bk), tc.want)
			require.Equal(t, []byte("0"), ps.Get(fee))
			require.Equal(t, []byte("[]"), ps.Get(pools))
			if tc.name == "missing account" {
				require.Nil(t, ak.GetAccount(ctx, auth.NewModuleAddress(types.ModuleName)))
			}
		})
	}

	ps, store := parent.KVStore(paramKey), parent.KVStore(key)
	ps.Set(fee, []byte("0"))
	ps.Set(pools, []byte("[]"))
	ps.Set(other, []byte("keep"))
	require.NoError(t, v2.CheckVersion(parent, 1, store, ps, ak, bk))
	require.ErrorContains(t, v2.CheckVersion(parent, 2, store, ps, ak, bk), "unexpected Swap parameter")
	require.NoError(t, v2.Migrate(parent, store, ps, ak, bk))
	require.NoError(t, v2.CheckVersion(parent, 2, store, ps, ak, bk))
	require.False(t, ps.Has(fee))
	require.False(t, ps.Has(pools))
	require.Equal(t, []byte("keep"), ps.Get(other))
	require.Empty(t, parent.EventManager().Events())
}
