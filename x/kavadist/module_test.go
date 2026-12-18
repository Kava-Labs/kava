package kavadist_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cometbft/cometbft/libs/log"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/server/api"
	"github.com/cosmos/cosmos-sdk/server/config"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/kavadist"
	"github.com/kava-labs/kava/x/kavadist/types"
)

func TestRetiredQueries(t *testing.T) {
	chain := app.NewTestApp().InitializeFromGenesisStates()
	require.Nil(t, kavadist.NewAppModuleBasic().GetQueryCmd())
	for _, method := range []string{"Balance", "Params"} {
		require.Nil(t, chain.GRPCQueryRouter().Route("/kava.kavadist.v1beta1.Query/"+method))
	}

	// The SDK gateway maps unknown paths to gRPC Unimplemented (HTTP 501).
	server := api.New(client.Context{}, log.NewNopLogger())
	chain.RegisterAPIRoutes(server, config.APIConfig{})
	for _, path := range []string{"balance", "parameters"} {
		rec := httptest.NewRecorder()
		server.GRPCGatewayRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/kava/kavadist/v1beta1/"+path, nil))
		require.Equal(t, http.StatusNotImplemented, rec.Code)
	}
}

func TestBankReportsKavaDistBalances(t *testing.T) {
	chain := app.NewTestApp().InitializeFromGenesisStates()
	ctx := chain.NewContext(false, tmproto.Header{})
	addr := chain.GetAccountKeeper().GetModuleAccount(ctx, types.KavaDistMacc).GetAddress()
	bank := chain.GetBankKeeper()
	req := &banktypes.QueryAllBalancesRequest{Address: addr.String()}

	resp, err := bank.AllBalances(sdk.WrapSDKContext(ctx), req)
	require.NoError(t, err)
	require.Empty(t, resp.Balances)

	funds := sdk.NewCoins(sdk.NewInt64Coin("hard", 200), sdk.NewInt64Coin("ukava", 100))
	require.NoError(t, chain.FundModuleAccount(ctx, types.KavaDistMacc, funds))
	resp, err = bank.AllBalances(sdk.WrapSDKContext(ctx), req)
	require.NoError(t, err)
	require.Equal(t, funds, resp.Balances)
}
