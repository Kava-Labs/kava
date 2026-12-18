package v2_test

import (
	"testing"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	paramstypes "github.com/cosmos/cosmos-sdk/x/params/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	v2 "github.com/kava-labs/kava/x/kavadist/migrations/v2"
	"github.com/kava-labs/kava/x/kavadist/types"
)

func TestMigrate(t *testing.T) {
	chain := app.NewTestApp().InitializeFromGenesisStates()
	ctx := chain.NewContext(false, tmproto.Header{})
	ak, bk := chain.GetAccountKeeper(), chain.GetBankKeeper()
	acc := ak.GetModuleAccount(ctx, types.KavaDistMacc).(*authtypes.ModuleAccount)
	acc.Permissions = []string{authtypes.Minter}
	require.NoError(t, acc.SetSequence(17))
	ak.SetModuleAccount(ctx, acc)
	funds := sdk.NewCoins(sdk.NewInt64Coin("ukava", 123), sdk.NewInt64Coin("hard", 456))
	require.NoError(t, chain.FundModuleAccount(ctx, types.KavaDistMacc, funds))
	supply := bk.GetSupply(ctx, "ukava")

	store := ctx.KVStore(chain.GetKVStoreKey(types.StoreKey))
	params := ctx.KVStore(chain.GetKVStoreKey(paramstypes.StoreKey))
	// v1 used the timestamp prefix as both the store prefix and the key.
	clock := []byte{0x01, 0x01}
	store.Set(clock, []byte("time"))
	keys := []string{"kavadist/Active", "kavadist/Periods", "kavadist/InfrastructureParams"}
	for _, key := range keys {
		params.Set([]byte(key), []byte("legacy"))
	}
	other := []byte("kavadist-other/Active")
	params.Set(other, []byte("preserved"))

	// Repeating the operation on a cleaned store must be harmless.
	for range 2 {
		require.NoError(t, v2.Migrate(ctx, store, params, ak))
		require.False(t, store.Has(clock))
		for _, key := range keys {
			require.False(t, params.Has([]byte(key)))
		}
		require.Equal(t, []byte("preserved"), params.Get(other))
		got := ak.GetAccount(ctx, acc.GetAddress()).(*authtypes.ModuleAccount)
		require.Equal(t, acc.BaseAccount, got.BaseAccount)
		require.Equal(t, acc.Name, got.Name)
		require.Empty(t, got.Permissions)
	}

	require.PanicsWithError(t, "module account kavadist does not have permissions to mint tokens: unauthorized", func() {
		require.NoError(t, bk.MintCoins(ctx, types.KavaDistMacc, funds))
	})
	require.Equal(t, funds, bk.GetAllBalances(ctx, acc.GetAddress()))
	require.Equal(t, supply, bk.GetSupply(ctx, "ukava"))
}

func TestMigrateMissingAccount(t *testing.T) {
	chain := app.NewTestApp().InitializeFromGenesisStates()
	ctx := chain.NewContext(false, tmproto.Header{})
	ak := chain.GetAccountKeeper()
	acc := ak.GetModuleAccount(ctx, types.KavaDistMacc)
	ak.RemoveAccount(ctx, acc)
	store := ctx.KVStore(chain.GetKVStoreKey(types.StoreKey))
	params := ctx.KVStore(chain.GetKVStoreKey(paramstypes.StoreKey))
	key := []byte("kavadist/Active")
	params.Set(key, []byte("true"))

	require.ErrorContains(t, v2.Migrate(ctx, store, params, ak), "missing or invalid kavadist module account")
	require.Nil(t, ak.GetAccount(ctx, acc.GetAddress()))
	require.True(t, params.Has(key))
}
