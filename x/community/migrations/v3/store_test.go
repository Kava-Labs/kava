package v3_test

import (
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	legacy "github.com/kava-labs/kava/x/community/migrations/internal/v2"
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
			params := legacy.Params{
				UpgradeTimeDisableInflation:           tc.switchTime,
				StakingRewardsPerSecond:               rate,
				UpgradeTimeSetStakingRewardsPerSecond: sdkmath.LegacyNewDec(12345),
			}
			store.Set(types.ParamsKey, cdc.MustMarshal(&params))

			require.NoError(t, v3.MigrateStore(store, cdc))
			want := types.NewParams(rate)
			require.Equal(t, cdc.MustMarshal(&want), store.Get(types.ParamsKey))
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

	invalid := legacy.Params{StakingRewardsPerSecond: sdkmath.LegacyNewDec(-1)}
	for _, bz := range [][]byte{{0xff}, {0x1a, 0x01, '0'}, cdc.MustMarshal(&invalid)} {
		store.Set(types.ParamsKey, bz)
		require.Error(t, v3.MigrateStore(store, cdc))
		require.Equal(t, bz, store.Get(types.ParamsKey))
	}
}
