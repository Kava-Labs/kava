package keeper_test

import (
	"testing"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/kavadist/keeper"
	"github.com/kava-labs/kava/x/kavadist/types"
)

func TestQueries(t *testing.T) {
	chain := app.NewTestApp().InitializeFromGenesisStates()
	ctx := chain.NewContext(false, tmproto.Header{})
	server := chain.NewQueryServerTestHelper(ctx)
	types.RegisterQueryServer(server, keeper.NewQueryServerImpl(chain.GetKavadistKeeper()))
	client := types.NewQueryClient(server)

	params, err := client.Params(t.Context(), &types.QueryParamsRequest{})
	require.NoError(t, err)
	require.Equal(t, types.Params{}, params.Params)

	balance, err := client.Balance(t.Context(), &types.QueryBalanceRequest{})
	require.NoError(t, err)
	require.Empty(t, balance.Coins)

	funds := sdk.NewCoins(sdk.NewInt64Coin("ukava", 100), sdk.NewInt64Coin("hard", 200))
	require.NoError(t, chain.FundModuleAccount(ctx, types.KavaDistMacc, funds))
	balance, err = client.Balance(t.Context(), &types.QueryBalanceRequest{})
	require.NoError(t, err)
	require.Equal(t, funds, balance.Coins)
}
