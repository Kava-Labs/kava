package savings_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	sdkmath "cosmossdk.io/math"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	tmtime "github.com/cometbft/cometbft/types/time"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/savings"
	"github.com/kava-labs/kava/x/savings/keeper"
	"github.com/kava-labs/kava/x/savings/types"
)

type GenesisTestSuite struct {
	suite.Suite

	app     app.TestApp
	genTime time.Time
	ctx     sdk.Context
	keeper  keeper.Keeper
	addrs   []sdk.AccAddress
}

func (suite *GenesisTestSuite) SetupTest() {
	tApp := app.NewTestApp()
	suite.genTime = tmtime.Canonical(time.Date(2022, 1, 1, 1, 1, 1, 1, time.UTC))
	suite.ctx = tApp.NewContext(true, tmproto.Header{Height: 1, Time: suite.genTime})
	suite.keeper = tApp.GetSavingsKeeper()
	suite.app = tApp

	_, addrs := app.GeneratePrivKeyAddressPairs(3)
	suite.addrs = addrs
}

func (suite *GenesisTestSuite) TestGenesisAndQueries() {
	mod := savings.AppModuleBasic{}
	cdc := suite.app.AppCodec()
	suite.JSONEq(`{"deposits":[]}`, string(mod.DefaultGenesis(cdc)))
	suite.Error(mod.ValidateGenesis(cdc, nil, []byte(`{"params":{"supported_denoms":["ukava"]}}`)))
	router := suite.app.GRPCQueryRouter()
	suite.Nil(router.Route("/kava.savings.v1beta1.Query/Params"))
	suite.NotNil(router.Route("/kava.savings.v1beta1.Query/Deposits"))
	suite.NotNil(router.Route("/kava.savings.v1beta1.Query/TotalSupply"))
}

func (suite *GenesisTestSuite) TestInitExportGenesis() {
	depositAmt := sdk.NewCoins(sdk.NewCoin("ukava", sdkmath.NewInt(1e8)))

	deposits := types.Deposits{
		types.NewDeposit(
			suite.addrs[0],
			depositAmt, // 100 ukava
		),
	}
	savingsGenesis := types.NewGenesisState(deposits)

	authBuilder := app.NewAuthBankGenesisBuilder().
		WithSimpleModuleAccount(types.ModuleAccountName, depositAmt)

	cdc := suite.app.AppCodec()
	suite.NotPanics(
		func() {
			suite.app.InitializeFromGenesisStatesWithTime(
				suite.genTime,
				authBuilder.BuildMarshalled(cdc),
				app.GenesisState{types.ModuleName: cdc.MustMarshalJSON(&savingsGenesis)},
			)
		},
	)

	exportedGenesis := savings.ExportGenesis(suite.ctx, suite.keeper)
	suite.Equal(savingsGenesis, exportedGenesis)
	suite.NotContains(string(cdc.MustMarshalJSON(&exportedGenesis)), "params")
}

func TestGenesisTestSuite(t *testing.T) {
	suite.Run(t, new(GenesisTestSuite))
}
