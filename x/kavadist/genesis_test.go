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

func TestLegacyAccountWithoutKavaDistGenesis(t *testing.T) {
	chain := app.NewTestApp()
	gs := app.NewDefaultGenesisState()
	funds := sdk.NewCoins(sdk.NewInt64Coin("ukava", 100))
	maps.Copy(gs, app.NewAuthBankGenesisBuilder().
		WithSimpleModuleAccount(types.KavaDistMacc, funds, authtypes.Minter).
		BuildMarshalled(chain.AppCodec()))
	delete(gs, types.ModuleName)
	data, err := json.Marshal(app.GenesisStateWithSingleValidator(&chain, gs))
	require.NoError(t, err)
	chain.InitChain(abci.RequestInitChain{
		Time: time.Unix(1700000000, 0).UTC(), ChainId: app.TestChainId, InitialHeight: 1,
		ConsensusParams: sims.DefaultConsensusParams, AppStateBytes: data,
	})
	chain.Commit()

	ctx := chain.NewContext(true, tmproto.Header{})
	ak := chain.GetAccountKeeper()
	addr := ak.GetModuleAddress(types.KavaDistMacc)
	acc := ak.GetAccount(ctx, addr).(*authtypes.ModuleAccount)
	require.False(t, acc.HasPermission(authtypes.Minter))
	require.Equal(t, funds, chain.GetBankKeeper().GetAllBalances(ctx, addr))
}

func TestGenesis(t *testing.T) {
	for _, name := range []string{"fresh", "legacy"} {
		t.Run(name, func(t *testing.T) {
			chain := app.NewTestApp()
			cdc := chain.AppCodec()
			start := time.Unix(1700000000, 0).UTC()
			gs := app.GenesisState{}
			var funds sdk.Coins
			if name == "legacy" {
				funds = sdk.NewCoins(sdk.NewInt64Coin("ukava", 1_000_000))
				gs = app.NewAuthBankGenesisBuilder().
					WithSimpleModuleAccount(types.KavaDistMacc, funds, authtypes.Minter).
					BuildMarshalled(cdc)
				period := types.Period{
					Start: start, End: start.Add(time.Hour), Inflation: sdk.MustNewDecFromStr("1.05"),
				}
				gs[types.ModuleName] = cdc.MustMarshalJSON(&types.GenesisState{
					PreviousBlockTime: start,
					Params: types.Params{
						Active: true, Periods: []types.Period{period},
						InfrastructureParams: types.InfrastructureParams{InfrastructurePeriods: types.Periods{period}},
					},
				})
			}
			chain.InitializeFromGenesisStatesWithTime(start.Add(time.Minute), gs)
			ctx := chain.NewContext(false, tmproto.Header{})
			ak := chain.GetAccountKeeper()
			bk := chain.GetBankKeeper()
			addr, permissions := ak.GetModuleAddressAndPermissions(types.KavaDistMacc)
			require.Empty(t, permissions)
			acc := ak.GetAccount(ctx, addr).(*authtypes.ModuleAccount)
			require.False(t, acc.HasPermission(authtypes.Minter))
			require.NotNil(t, ak.GetAccount(ctx, ak.GetModuleAddress(types.FundModuleAccount)))
			require.True(t, funds.IsEqual(bk.GetAllBalances(ctx, addr)))
			_, exists := chain.GetParamsKeeper().GetSubspace(types.ModuleName)
			require.False(t, exists)

			key := chain.GetKVStoreKey(types.StoreKey)
			it := ctx.KVStore(key).Iterator(nil, nil)
			require.False(t, it.Valid())
			require.NoError(t, it.Close())
			am := kavadist.NewAppModule(chain.GetKavadistKeeper(), ak, key, chain.GetKVStoreKey(paramstypes.StoreKey))
			require.JSONEq(t, string(am.DefaultGenesis(cdc)), string(am.ExportGenesis(ctx, cdc)))
			_, begins := any(am).(module.BeginBlockAppModule)
			_, ends := any(am).(module.EndBlockAppModule)
			require.False(t, begins)
			require.False(t, ends)
		})
	}
}
