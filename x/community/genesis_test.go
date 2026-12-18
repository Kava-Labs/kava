package community_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	sdkmath "cosmossdk.io/math"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/kava-labs/kava/x/community"
	"github.com/kava-labs/kava/x/community/testutil"
	"github.com/kava-labs/kava/x/community/types"
)

type genesisTestSuite struct {
	testutil.Suite
}

func (suite *genesisTestSuite) SetupTest() {
	suite.Suite.SetupTest()
}

func TestGenesisTestSuite(t *testing.T) {
	suite.Run(t, new(genesisTestSuite))
}

func (suite *genesisTestSuite) TestInitGenesis() {

	accountKeeper := suite.App.GetAccountKeeper()

	genesisState := types.NewGenesisState(
		types.NewParams(sdkmath.LegacyNewDec(1000)),
		types.NewStakingRewardsState(
			time.Date(1997, 1, 1, 0, 0, 0, 0, time.UTC),
			sdkmath.LegacyMustNewDecFromStr("0.100000000000000000"),
		),
	)

	suite.Require().NoError(genesisState.Validate())
	suite.NotPanics(func() {
		community.InitGenesis(suite.Ctx, suite.Keeper, accountKeeper, genesisState)
	})

	// check for module account this way b/c GetModuleAccount creates if not existing.
	acc := accountKeeper.GetAccount(suite.Ctx, suite.MaccAddress)
	suite.NotNil(acc)
	_, ok := acc.(authtypes.ModuleAccountI)
	suite.True(ok)

	keeper := suite.App.GetCommunityKeeper()
	storedParams, found := keeper.GetParams(suite.Ctx)
	suite.True(found)
	suite.Equal(genesisState.Params, storedParams)

	stakingRewardsState := keeper.GetStakingRewardsState(suite.Ctx)
	suite.Equal(genesisState.StakingRewardsState, stakingRewardsState)
}

func (suite *genesisTestSuite) TestExportGenesis() {
	params := types.DefaultParams()
	params.StakingRewardsPerSecond = sdkmath.LegacyNewDec(1000)
	suite.Keeper.SetParams(suite.Ctx, params)

	stakingRewardsState := types.NewStakingRewardsState(
		time.Date(1997, 1, 1, 0, 0, 0, 0, time.UTC),
		sdkmath.LegacyMustNewDecFromStr("0.100000000000000000"),
	)
	suite.Keeper.SetStakingRewardsState(suite.Ctx, stakingRewardsState)

	genesisState := community.ExportGenesis(suite.Ctx, suite.Keeper)

	suite.Equal(params, genesisState.Params)
	suite.Equal(stakingRewardsState, genesisState.StakingRewardsState)
}

func (suite *genesisTestSuite) TestInitExportIsLossless() {
	genesisState := types.NewGenesisState(
		types.NewParams(sdkmath.LegacyNewDec(1000)),
		types.NewStakingRewardsState(
			time.Date(1997, 1, 1, 0, 0, 0, 0, time.UTC),
			sdkmath.LegacyMustNewDecFromStr("0.100000000000000000"),
		),
	)

	community.InitGenesis(suite.Ctx, suite.Keeper, suite.App.GetAccountKeeper(), genesisState)
	exportedState := community.ExportGenesis(suite.Ctx, suite.Keeper)

	suite.Equal(genesisState, exportedState)
}

func (suite *genesisTestSuite) TestGenesisSchema() {
	cdc := suite.App.AppCodec()
	am := community.NewAppModule(suite.Keeper, suite.App.GetAccountKeeper())
	gs := am.DefaultGenesis(cdc)
	suite.Require().NoError(am.ValidateGenesis(cdc, nil, gs))
	var state types.GenesisState
	cdc.MustUnmarshalJSON(gs, &state)
	suite.JSONEq(`{"staking_rewards_per_second":"0.000000000000000000"}`, string(cdc.MustMarshalJSON(&state.Params)))

	for _, field := range []string{
		`"upgrade_time_disable_inflation":"0001-01-01T00:00:00Z"`,
		`"upgrade_time_set_staking_rewards_per_second":"0.000000000000000000"`,
	} {
		old := []byte(`{"params":{"staking_rewards_per_second":"0",` + field +
			`},"staking_rewards_state":{"last_truncation_error":"0"}}`)
		suite.ErrorContains(am.ValidateGenesis(cdc, nil, old), "unknown field")
		suite.Panics(func() { am.InitGenesis(suite.Ctx, cdc, old) })
	}
}
