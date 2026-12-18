package kavadist_test

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	paramstypes "github.com/cosmos/cosmos-sdk/x/params/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/kavadist"
	"github.com/kava-labs/kava/x/kavadist/types"
)

func TestGenesisRejectsMinter(t *testing.T) {
	for _, omit := range []bool{false, true} {
		chain := app.NewTestApp()
		gs := app.NewDefaultGenesisState()
		maps.Copy(gs, app.NewAuthBankGenesisBuilder().
			WithSimpleModuleAccount(types.KavaDistMacc, sdk.NewCoins(), authtypes.Minter).
			BuildMarshalled(chain.AppCodec()))
		if omit {
			// Omitting KavaDist must not bypass the check of accounts in x/auth.
			delete(gs, types.ModuleName)
		}
		data, err := json.Marshal(app.GenesisStateWithSingleValidator(&chain, gs))
		require.NoError(t, err)
		require.PanicsWithError(t, "kavadist: invalid module permission minter", func() {
			chain.InitChain(abci.RequestInitChain{
				Time: time.Unix(1700000000, 0).UTC(), ChainId: app.TestChainId, InitialHeight: 1,
				ConsensusParams: sims.DefaultConsensusParams, AppStateBytes: data,
			})
		})
	}
}

func TestGenesis(t *testing.T) {
	chain := app.NewTestApp()
	cdc := chain.AppCodec()
	funds := sdk.NewCoins(sdk.NewInt64Coin("ukava", 1_000_000))
	gs := app.NewAuthBankGenesisBuilder().
		WithSimpleModuleAccount(types.KavaDistMacc, funds).
		BuildMarshalled(cdc)
	chain.InitializeFromGenesisStates(gs)
	ctx := chain.NewContext(false, tmproto.Header{})
	ak := chain.GetAccountKeeper()
	for _, name := range []string{types.KavaDistMacc, types.FundModuleAccount} {
		addr, permissions := ak.GetModuleAddressAndPermissions(name)
		require.Empty(t, permissions)
		acc := ak.GetAccount(ctx, addr).(*authtypes.ModuleAccount)
		require.Equal(t, name, acc.GetName())
		require.Empty(t, acc.GetPermissions())
	}
	require.Equal(t, funds, chain.GetBankKeeper().GetAllBalances(ctx, ak.GetModuleAddress(types.KavaDistMacc)))
	_, exists := chain.GetParamsKeeper().GetSubspace(types.ModuleName)
	require.False(t, exists)

	key := chain.GetKVStoreKey(types.StoreKey)
	it := ctx.KVStore(key).Iterator(nil, nil)
	require.False(t, it.Valid())
	require.NoError(t, it.Close())
	am := kavadist.NewAppModule(ak, key, chain.GetKVStoreKey(paramstypes.StoreKey))
	require.JSONEq(t, "{}", string(am.DefaultGenesis(cdc)))
	require.JSONEq(t, "{}", string(am.ExportGenesis(ctx, cdc)))
	require.NoError(t, am.ValidateGenesis(cdc, nil, am.DefaultGenesis(cdc)))
	for _, old := range []string{`{"params":{}}`, `{"previous_block_time":"1970-01-01T00:00:01Z"}`} {
		require.Error(t, am.ValidateGenesis(cdc, nil, []byte(old)))
		require.Panics(t, func() { am.InitGenesis(ctx, cdc, []byte(old)) })
	}
	_, begins := any(am).(module.BeginBlockAppModule)
	_, ends := any(am).(module.EndBlockAppModule)
	require.False(t, begins)
	require.False(t, ends)
}
