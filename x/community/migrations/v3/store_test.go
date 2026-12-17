package v3_test

import (
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	v3 "github.com/kava-labs/kava/x/community/migrations/v3"
	"github.com/kava-labs/kava/x/community/types"
)

func TestMigrateStore(t *testing.T) {
	cdc := app.MakeEncodingConfig().Marshaler
	key := sdk.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContext(key, sdk.NewTransientStoreKey("transient_test"))
	store := ctx.KVStore(key)
	rate := sdkmath.LegacyMustNewDecFromStr("317097.919837645865043125")
	for _, tc := range []struct {
		name       string
		switchTime time.Time
	}{
		{"completed", time.Time{}},
		{"pending", time.Unix(1800000000, 0).UTC()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := types.NewParams(tc.switchTime, rate, sdkmath.LegacyNewDec(12345))
			store.Set(types.ParamsKey, cdc.MustMarshal(&params))

			require.NoError(t, v3.MigrateStore(store, cdc))
			var got types.Params
			cdc.MustUnmarshal(store.Get(types.ParamsKey), &got)
			require.Equal(t, types.NewParams(time.Time{}, rate, sdkmath.LegacyZeroDec()), got)
			require.False(t, store.Has(types.StakingRewardsStateKey))

			after := store.Get(types.ParamsKey)
			require.NoError(t, v3.MigrateStore(store, cdc))
			require.Equal(t, after, store.Get(types.ParamsKey))
		})
	}
}

func TestMigrateStoreRejectsInvalidParams(t *testing.T) {
	cdc := app.MakeEncodingConfig().Marshaler
	key := sdk.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContext(key, sdk.NewTransientStoreKey("transient_test"))
	store := ctx.KVStore(key)
	require.Error(t, v3.MigrateStore(store, cdc))
	require.False(t, store.Has(types.ParamsKey))

	invalid := types.NewParams(time.Time{}, sdkmath.LegacyNewDec(-1), sdkmath.LegacyNewDec(2))
	for _, bz := range [][]byte{{0xff}, cdc.MustMarshal(&invalid)} {
		store.Set(types.ParamsKey, bz)
		require.Error(t, v3.MigrateStore(store, cdc))
		require.Equal(t, bz, store.Get(types.ParamsKey))
	}
}
