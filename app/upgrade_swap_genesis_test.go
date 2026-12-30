package app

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
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"

	swap "github.com/kava-labs/kava/x/swap/types"
)

func TestRetiredSwapGenesis(t *testing.T) {
	chain := NewTestApp().InitializeFromGenesisStates()
	ctx := chain.NewContext(false, tmproto.Header{Height: 2})
	requireSwapRetired(t, &chain.App, ctx)
	genesis := chain.mm.Modules[swap.ModuleName].(module.HasGenesis)
	require.JSONEq(t, "{}", string(genesis.DefaultGenesis(chain.appCodec)))
	require.JSONEq(t, "{}", string(genesis.ExportGenesis(ctx, chain.appCodec)))
	for _, name := range []string{
		"kava.swap.v1beta1.Params", "kava.swap.v1beta1.AllowedPool",
		"kava.swap.v1beta1.PoolRecord", "kava.swap.v1beta1.ShareRecord",
	} {
		require.Nil(t, proto.MessageType(name))
	}
	cfg := MakeEncodingConfig()
	for _, old := range []string{`{"params":{"allowed_pools":[]}}`, `{"pool_records":[]}`, `{"share_records":[]}`} {
		require.Error(t, genesis.ValidateGenesis(chain.appCodec, cfg.TxConfig, json.RawMessage(old)))
	}
}

func TestSwapRejectsUnsettledGenesis(t *testing.T) {
	for _, tc := range []struct {
		funds       sdk.Coins
		permissions []string
		want        string
	}{
		{sdk.NewCoins(ukava(1)), nil, "unexpected Swap genesis balance 1ukava"},
		{sdk.NewCoins(), []string{auth.Minter}, "swap: invalid module permission minter"},
	} {
		for _, partial := range []bool{false, true} {
			chain := NewTestApp()
			gs := NewDefaultGenesisState()
			maps.Copy(gs, NewAuthBankGenesisBuilder().WithSimpleModuleAccount(swap.ModuleName, tc.funds, tc.permissions...).
				BuildMarshalled(chain.AppCodec()))
			if partial {
				delete(gs, swap.ModuleName)
			}
			data, err := json.Marshal(GenesisStateWithSingleValidator(&chain, gs))
			require.NoError(t, err)
			require.PanicsWithError(t, tc.want, func() {
				chain.InitChain(abci.RequestInitChain{
					Time: time.Unix(1700000000, 0).UTC(), ChainId: TestChainId, InitialHeight: 1,
					ConsensusParams: sims.DefaultConsensusParams, AppStateBytes: data,
				})
			})
		}
	}
}
