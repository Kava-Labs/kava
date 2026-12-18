package v2_test

import (
	"encoding/hex"
	"testing"

	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	v2 "github.com/kava-labs/kava/x/community/migrations/v2"
	v3 "github.com/kava-labs/kava/x/community/migrations/v3"
	"github.com/kava-labs/kava/x/community/types"
)

func TestMigrateStore(t *testing.T) {
	cdc := app.MakeEncodingConfig().Marshaler
	key := sdk.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContext(key, sdk.NewTransientStoreKey("transient_test"))
	store := ctx.KVStore(key)
	require.NoError(t, v2.Migrate(ctx, store, cdc))

	// Exact v0.28.2 encoding of the zero timestamp and two zero rates.
	require.Equal(t, "0a0b088092b8c398feffffff011201301a0130", hex.EncodeToString(store.Get(types.ParamsKey)))

	require.NoError(t, v3.MigrateStore(store, cdc))
	want := types.DefaultParams()
	require.Equal(t, cdc.MustMarshal(&want), store.Get(types.ParamsKey))
}
