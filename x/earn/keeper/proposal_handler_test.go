package keeper_test

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/kava-labs/kava/x/earn/keeper"
	"github.com/kava-labs/kava/x/earn/testutil"
	"github.com/kava-labs/kava/x/earn/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	"github.com/stretchr/testify/suite"
)

type proposalTestSuite struct {
	testutil.Suite
}

func (suite *proposalTestSuite) SetupTest() {
	suite.Suite.SetupTest()
	suite.Keeper.SetParams(suite.Ctx, types.DefaultParams())
}

func TestProposalTestSuite(t *testing.T) {
	suite.Run(t, new(proposalTestSuite))
}

func (suite *proposalTestSuite) TestCommunityWithdrawProposal() {
	distKeeper := suite.App.GetDistrKeeper()
	ctx := suite.Ctx
	macc := distKeeper.GetDistributionAccount(ctx)
	fundAmount := sdk.NewCoins(sdk.NewInt64Coin("ukava", 100000000))
	depositAmount := sdk.NewCoin("ukava", sdkmath.NewInt(10000000))
	remaining := fundAmount.Sub(depositAmount)
	suite.Require().NoError(suite.App.FundModuleAccount(ctx, macc.GetName(), remaining))
	feePool := distKeeper.GetFeePool(ctx)
	feePool.CommunityPool = sdk.NewDecCoinsFromCoins(remaining...)
	distKeeper.SetFeePool(ctx, feePool)
	suite.CreateVault("ukava", types.StrategyTypes{types.STRATEGY_TYPE_SAVINGS}, false, nil)
	fund := suite.AccountKeeper.GetModuleAccount(ctx, kavadist.FundModuleAccount)
	suite.Require().NoError(suite.App.FundModuleAccount(ctx, fund.GetName(), sdk.NewCoins(depositAmount)))
	suite.SeedPosition(fund.GetAddress(), depositAmount)

	withdraw := types.NewCommunityPoolWithdrawProposal("test title",
		"desc", depositAmount)
	err := keeper.HandleCommunityPoolWithdrawProposal(ctx, suite.Keeper, withdraw)
	suite.Require().NoError(err)
	balance := suite.BankKeeper.GetAllBalances(ctx, macc.GetAddress())
	suite.Require().Equal(fundAmount, balance)
	feePool = distKeeper.GetFeePool(ctx)
	communityPoolBalance, change := feePool.CommunityPool.TruncateDecimal()
	suite.Require().Equal(fundAmount, communityPoolBalance)
	suite.Require().True(change.Empty())
}
