package liquid_test

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/liquid/types"
)

func TestLiquidGenesisRejectsMinter(t *testing.T) {
	for _, omit := range []bool{false, true} {
		chain := app.NewTestApp()
		gs := app.NewDefaultGenesisState()
		maps.Copy(gs, app.NewAuthBankGenesisBuilder().
			WithSimpleModuleAccount(types.ModuleAccountName, sdk.NewCoins(), authtypes.Minter, authtypes.Burner).
			BuildMarshalled(chain.AppCodec()))
		if omit {
			delete(gs, types.ModuleName)
		}
		data, err := json.Marshal(app.GenesisStateWithSingleValidator(&chain, gs))
		require.NoError(t, err)
		require.PanicsWithError(t, "liquid module account must have only the burner permission, got [minter burner]", func() {
			chain.InitChain(abci.RequestInitChain{
				Time: time.Unix(1700000000, 0).UTC(), ChainId: app.TestChainId, InitialHeight: 1,
				ConsensusParams: sims.DefaultConsensusParams, AppStateBytes: data,
			})
		})
	}
}

func TestLiquidModuleAccount(t *testing.T) {
	chain := app.NewTestApp()
	chain.InitializeFromGenesisStates()
	ctx := chain.NewContext(false, tmproto.Header{})
	ak, lk := chain.GetAccountKeeper(), chain.GetLiquidKeeper()
	addr, permissions := ak.GetModuleAddressAndPermissions(types.ModuleAccountName)
	require.Equal(t, []string{authtypes.Burner}, permissions)
	require.NoError(t, lk.Migrate1to2(ctx))
	require.Nil(t, ak.GetAccount(ctx, addr), "unused Liquid should not allocate an account number")

	acc := ak.GetModuleAccount(ctx, types.ModuleAccountName).(*authtypes.ModuleAccount)
	require.Equal(t, permissions, acc.Permissions)
	require.NoError(t, lk.ValidateModuleAccount(ctx))
	require.NoError(t, lk.Migrate1to2(ctx))
	require.Equal(t, acc, ak.GetAccount(ctx, addr))

	// Do not grant missing burn authority, accept extra permissions or
	// overwrite a regular account at the module address.
	for _, invalid := range []authtypes.AccountI{
		authtypes.NewEmptyModuleAccount(types.ModuleAccountName, authtypes.Minter),
		authtypes.NewEmptyModuleAccount(types.ModuleAccountName, authtypes.Burner, authtypes.Staking),
		authtypes.NewBaseAccountWithAddress(addr),
	} {
		ak.SetAccount(ctx, invalid)
		require.Error(t, lk.ValidateModuleAccount(ctx))
		require.Error(t, lk.Migrate1to2(ctx))
		require.Equal(t, invalid, ak.GetAccount(ctx, addr))
	}
}
