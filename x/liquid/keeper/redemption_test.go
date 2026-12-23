package keeper_test

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	"github.com/cosmos/cosmos-sdk/x/staking"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/liquid/types"
)

// Characterize the whole-token conversion in TransferDelegation. Burning the
// same five units in pieces can restore fewer shares than a single burn.
func (suite *KeeperTestSuite) TestBurnDerivative_SplitAfterSlash() {
	_, addrs := app.GeneratePrivKeyAddressPairs(3)
	operator, holder, other := addrs[0], addrs[1], addrs[2]
	val := sdk.ValAddress(operator)
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	denom := suite.Keeper.GetLiquidStakingTokenDenom(val)
	suite.CreateAccountWithAddress(operator, suite.NewBondCoins(i(14_999_995)))
	suite.CreateNewUnbondedValidator(val, i(14_999_995))
	suite.AddCoinsToModule(types.ModuleAccountName, suite.NewBondCoins(i(5)))
	suite.CreateDelegation(val, backer, i(5))
	locked := suite.NewBondCoins(i(2))
	suite.CreateVestingAccountWithAddress(holder, locked.Add(c(denom, 5)), locked)

	// The slash takes the price to 0.8. Staking another 4,000,000 tokens
	// buys 5,000,000 shares at that price without diluting Liquid.
	staking.EndBlocker(suite.Ctx, suite.StakingKeeper)
	suite.SlashValidator(val, d("0.2"))
	suite.CreateAccountWithAddress(other, suite.NewBondCoins(i(4_000_000)))
	suite.Require().Equal(sdk.NewDec(5_000_000), suite.CreateDelegation(val, other, i(4_000_000)))
	suite.DelegationSharesEqual(val, backer, sdk.NewDec(5))
	quote, err := suite.Keeper.GetDerivativeValue(suite.Ctx, denom)
	suite.Require().NoError(err)
	suite.Require().Equal(suite.NewBondCoin(i(4)), quote)

	for _, tc := range []struct {
		name   string
		burns  []int64
		shares sdk.Dec
		free   int64
	}{
		{"whole", []int64{5}, sdk.NewDec(5), 2},
		// For a two-unit burn, only one token is redelegated. It buys
		// 19,999,998 / 15,999,999 shares at the intermediate rate.
		{"two then three", []int64{2, 3}, d("3.749999796874971679"), 1},
		{"three then two", []int64{3, 2}, d("3.749999859374983397"), 1},
	} {
		suite.T().Run(tc.name, func(t *testing.T) {
			ctx, _ := suite.Ctx.CacheContext()
			total := sdk.ZeroDec()
			for _, n := range tc.burns {
				received, err := suite.Keeper.BurnDerivative(ctx, holder, val, c(denom, n))
				require.NoError(t, err)
				total = total.Add(received)
			}
			require.Equal(t, tc.shares, total)
			user, found := suite.StakingKeeper.GetDelegation(ctx, holder, val)
			require.True(t, found)
			require.Equal(t, total, user.Shares)
			_, found = suite.StakingKeeper.GetDelegation(ctx, backer, val)
			require.False(t, found)
			require.True(t, suite.BankKeeper.GetSupply(ctx, denom).IsZero())
			validator, found := suite.StakingKeeper.GetValidator(ctx, val)
			require.True(t, found)
			require.Equal(t, i(16_000_000), validator.Tokens)
			require.Equal(t, sdk.NewDec(19_999_995).Add(total), validator.DelegatorShares)
			otherDel, found := suite.StakingKeeper.GetDelegation(ctx, other, val)
			require.True(t, found)
			require.Equal(t, sdk.NewDec(5_000_000), otherDel.Shares)
			account := suite.App.GetAccountKeeper().GetAccount(ctx, holder).(*vesting.PeriodicVestingAccount)
			require.Equal(t, locked, account.DelegatedVesting)
			require.Equal(t, suite.NewBondCoins(i(tc.free)), account.DelegatedFree)
			require.Equal(t, suite.NewBondCoins(i(2)), suite.BankKeeper.SpendableCoins(ctx, holder))
		})
	}
}

// Removing the only remaining delegation deletes an unbonded validator.
// The subsequent delegate fails, so the entire burn must roll back.
func (suite *KeeperTestSuite) TestBurnDerivative_LastUnbondedDelegation() {
	_, addrs := app.GeneratePrivKeyAddressPairs(2)
	operator, holder := addrs[0], addrs[1]
	val := sdk.ValAddress(operator)
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	coin := c(suite.Keeper.GetLiquidStakingTokenDenom(val), 10_000_000)
	suite.CreateAccountWithAddress(operator, suite.NewBondCoins(i(1_000_000)))
	suite.CreateNewUnbondedValidator(val, i(1_000_000))
	suite.CreateAccountWithAddress(holder, sdk.NewCoins(coin))
	suite.AddCoinsToModule(types.ModuleAccountName, suite.NewBondCoins(coin.Amount))
	shares := suite.CreateDelegation(val, backer, coin.Amount)
	ctx := suite.Ctx
	_, err := suite.StakingKeeper.Undelegate(ctx, operator, val, sdk.NewDec(1_000_000))
	suite.Require().NoError(err)
	before, found := suite.StakingKeeper.GetValidator(ctx, val)
	suite.Require().True(found)
	suite.Require().Equal(stakingtypes.Unbonded, before.Status)
	suite.Require().Equal(shares, before.DelegatorShares)

	ctx = ctx.WithEventManager(sdk.NewEventManager())
	_, err = suite.Keeper.BurnDerivative(ctx, holder, val, coin)
	suite.Require().ErrorIs(err, types.ErrNoValidatorFound)
	suite.Empty(ctx.EventManager().Events())
	after, found := suite.StakingKeeper.GetValidator(ctx, val)
	suite.Require().True(found)
	suite.Equal(before, after)
	suite.DelegationSharesEqual(val, backer, shares)
	suite.DelegationSharesEqual(val, holder, sdk.ZeroDec())
	suite.AccountBalanceEqual(holder, sdk.NewCoins(coin))
	suite.Equal(coin, suite.BankKeeper.GetSupply(ctx, coin.Denom))
}

// The backing delegation must stay linked to its source until any
// redelegation completes. A rejected burn leaves the receipt spendable.
func (suite *KeeperTestSuite) TestBurnDerivative_ReceivingRedelegation() {
	_, addrs := app.GeneratePrivKeyAddressPairs(3)
	src, dst, holder := sdk.ValAddress(addrs[0]), sdk.ValAddress(addrs[1]), addrs[2]
	for _, operator := range addrs[:2] {
		suite.CreateAccountWithAddress(operator, suite.NewBondCoins(i(1_000_000)))
		suite.CreateNewUnbondedValidator(sdk.ValAddress(operator), i(1_000_000))
	}
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	coin := c(suite.Keeper.GetLiquidStakingTokenDenom(dst), 1_000_000)
	suite.CreateAccountWithAddress(holder, sdk.NewCoins(coin))
	suite.AddCoinsToModule(types.ModuleAccountName, suite.NewBondCoins(coin.Amount))
	suite.CreateDelegation(src, backer, coin.Amount)
	staking.EndBlocker(suite.Ctx, suite.StakingKeeper)
	suite.CreateRedelegation(backer, src, dst, coin.Amount)

	ctx := suite.Ctx.WithEventManager(sdk.NewEventManager())
	_, err := suite.Keeper.BurnDerivative(ctx, holder, dst, coin)
	suite.Require().ErrorIs(err, types.ErrRedelegationsNotCompleted)
	suite.Empty(ctx.EventManager().Events())
	suite.True(suite.StakingKeeper.HasReceivingRedelegation(ctx, backer, dst))
	suite.DelegationSharesEqual(dst, backer, sdk.NewDecFromInt(coin.Amount))
	suite.Equal(coin, suite.BankKeeper.GetSupply(ctx, coin.Denom))
	suite.Equal(sdk.NewCoins(coin), suite.BankKeeper.SpendableCoins(ctx, holder))
}
