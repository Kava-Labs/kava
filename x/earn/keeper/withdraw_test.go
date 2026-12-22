package keeper_test

import (
	"math/big"
	"testing"

	errorsmod "cosmossdk.io/errors"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/kava-labs/kava/x/earn/keeper"

	"github.com/kava-labs/kava/x/earn/testutil"
	"github.com/kava-labs/kava/x/earn/types"
	"github.com/stretchr/testify/suite"
)

type withdrawTestSuite struct {
	testutil.Suite
}

func (suite *withdrawTestSuite) SetupTest() {
	suite.Suite.SetupTest()
	suite.Keeper.SetParams(suite.Ctx, types.DefaultParams())
}

func TestWithdrawTestSuite(t *testing.T) {
	suite.Run(t, new(withdrawTestSuite))
}

func (suite *withdrawTestSuite) TestWithdraw_NoVaultRecord() {
	vaultDenom := "usdx"
	startBalance := sdk.NewInt64Coin(vaultDenom, 1000)
	withdrawAmount := sdk.NewInt64Coin(vaultDenom, 100)

	suite.CreateVault(vaultDenom, types.StrategyTypes{types.STRATEGY_TYPE_HARD}, false, nil)

	acc := suite.CreateAccount(sdk.NewCoins(startBalance), 0)

	// Withdraw without having any prior deposits
	_, err := suite.Keeper.Withdraw(suite.Ctx, acc.GetAddress(), withdrawAmount, types.STRATEGY_TYPE_HARD)
	suite.Require().Error(err)
	suite.Require().ErrorIs(err, types.ErrVaultRecordNotFound)

	// No balance changes
	suite.AccountBalanceEqual(
		acc.GetAddress(),
		sdk.NewCoins(startBalance),
	)

	suite.ModuleAccountBalanceEqual(
		sdk.NewCoins(),
	)
}

func (suite *withdrawTestSuite) TestWithdraw_NoVaultShareRecord() {
	vaultDenom := "usdx"
	startBalance := sdk.NewInt64Coin(vaultDenom, 1000)

	acc1DepositAmount := sdk.NewCoin(vaultDenom, sdkmath.NewInt(100))
	acc2WithdrawAmount := sdk.NewInt64Coin(vaultDenom, 100)

	suite.CreateVault(vaultDenom, types.StrategyTypes{types.STRATEGY_TYPE_HARD}, false, nil)

	// Create deposit from acc1 so the VaultRecord exists in state
	acc1 := suite.CreateAccount(sdk.NewCoins(startBalance), 0)
	suite.SeedPosition(acc1.GetAddress(), acc1DepositAmount)

	acc2 := suite.CreateAccount(sdk.NewCoins(startBalance), 1)

	// Withdraw from acc2 without having any prior deposits
	_, err := suite.Keeper.Withdraw(suite.Ctx, acc2.GetAddress(), acc2WithdrawAmount, types.STRATEGY_TYPE_HARD)
	suite.Require().Error(err)
	suite.Require().ErrorIs(err, types.ErrVaultShareRecordNotFound)

	// No balance changes in acc2
	suite.AccountBalanceEqual(
		acc2.GetAddress(),
		sdk.NewCoins(startBalance),
	)

	suite.VaultTotalValuesEqual(sdk.NewCoins(acc1DepositAmount))
	suite.VaultTotalSharesEqual(types.NewVaultShares(
		types.NewVaultShare(acc1DepositAmount.Denom, sdk.NewDecFromInt(acc1DepositAmount.Amount)),
	))
}

func (suite *withdrawTestSuite) TestWithdraw_ExceedBalance() {
	vaultDenom := "usdx"
	startBalance := sdk.NewInt64Coin(vaultDenom, 1000)
	depositAmount := sdk.NewInt64Coin(vaultDenom, 100)
	withdrawAmount := sdk.NewInt64Coin(vaultDenom, 200)

	suite.CreateVault(vaultDenom, types.StrategyTypes{types.STRATEGY_TYPE_HARD}, false, nil)

	acc := suite.CreateAccount(sdk.NewCoins(startBalance), 0)

	suite.SeedPosition(acc.GetAddress(), depositAmount)

	_, err := suite.Keeper.Withdraw(suite.Ctx, acc.GetAddress(), withdrawAmount, types.STRATEGY_TYPE_HARD)
	suite.Require().Error(err)
	suite.Require().ErrorIs(err, types.ErrInsufficientValue)

	// Balances still the same after deposit
	suite.AccountBalanceEqual(
		acc.GetAddress(),
		sdk.NewCoins(startBalance.Sub(depositAmount)),
	)

	suite.VaultTotalValuesEqual(sdk.NewCoins(depositAmount))
	suite.VaultTotalSharesEqual(types.NewVaultShares(
		types.NewVaultShare(depositAmount.Denom, sdk.NewDecFromInt(depositAmount.Amount)),
	))
}

func (suite *withdrawTestSuite) TestWithdraw_Zero() {
	vaultDenom := "usdx"
	startBalance := sdk.NewInt64Coin(vaultDenom, 1000)
	withdrawAmount := sdk.NewInt64Coin(vaultDenom, 0)

	suite.CreateVault(vaultDenom, types.StrategyTypes{types.STRATEGY_TYPE_HARD}, false, nil)

	acc := suite.CreateAccount(sdk.NewCoins(startBalance), 0)

	_, err := suite.Keeper.Withdraw(suite.Ctx, acc.GetAddress(), withdrawAmount, types.STRATEGY_TYPE_HARD)
	suite.Require().Error(err)
	suite.Require().ErrorIs(err, types.ErrInsufficientAmount)

	// No changes in balances

	suite.AccountBalanceEqual(
		acc.GetAddress(),
		sdk.NewCoins(startBalance),
	)

	suite.ModuleAccountBalanceEqual(
		sdk.NewCoins(),
	)
}

func (suite *withdrawTestSuite) TestWithdraw_InvalidVault() {
	vaultDenom := "usdx"
	startBalance := sdk.NewInt64Coin(vaultDenom, 1000)
	withdrawAmount := sdk.NewInt64Coin(vaultDenom, 1001)

	// Vault not created -- doesn't exist

	acc := suite.CreateAccount(sdk.NewCoins(startBalance), 0)

	_, err := suite.Keeper.Withdraw(suite.Ctx, acc.GetAddress(), withdrawAmount, types.STRATEGY_TYPE_HARD)
	suite.Require().Error(err)
	suite.Require().ErrorIs(err, types.ErrInvalidVaultDenom)

	// No changes in balances

	suite.AccountBalanceEqual(
		acc.GetAddress(),
		sdk.NewCoins(startBalance),
	)

	suite.ModuleAccountBalanceEqual(
		sdk.NewCoins(),
	)
}

func (suite *withdrawTestSuite) TestWithdraw_InvalidStrategy() {
	vaultDenom := "usdx"
	startBalance := sdk.NewInt64Coin(vaultDenom, 1000)
	withdrawAmount := sdk.NewInt64Coin(vaultDenom, 1001)

	suite.CreateVault(vaultDenom, types.StrategyTypes{types.STRATEGY_TYPE_HARD}, false, nil)

	acc := suite.CreateAccount(sdk.NewCoins(startBalance), 0)

	_, err := suite.Keeper.Withdraw(suite.Ctx, acc.GetAddress(), withdrawAmount, types.STRATEGY_TYPE_SAVINGS)
	suite.Require().Error(err)
	suite.Require().ErrorIs(err, types.ErrInvalidVaultStrategy)
}

func (suite *withdrawTestSuite) TestWithdraw_FullBalance() {
	vaultDenom := "usdx"
	startBalance := sdk.NewInt64Coin(vaultDenom, 1000)
	depositAmount := sdk.NewInt64Coin(vaultDenom, 100)
	withdrawAmount := sdk.NewInt64Coin(vaultDenom, 100)

	suite.CreateVault(vaultDenom, types.StrategyTypes{types.STRATEGY_TYPE_HARD}, false, nil)

	acc := suite.CreateAccount(sdk.NewCoins(startBalance), 0)

	suite.SeedPosition(acc.GetAddress(), depositAmount)

	_, err := suite.Keeper.Withdraw(suite.Ctx, acc.GetAddress(), withdrawAmount, types.STRATEGY_TYPE_HARD)
	suite.Require().NoError(err)

	// No net changes in balances
	suite.AccountBalanceEqual(
		acc.GetAddress(),
		sdk.NewCoins(startBalance),
	)

	suite.ModuleAccountBalanceEqual(
		sdk.NewCoins(),
	)
}

func (suite *withdrawTestSuite) TestWithdraw_Partial() {
	vaultDenom := "usdx"
	startBalance := sdk.NewInt64Coin(vaultDenom, 1000)
	depositAmount := sdk.NewInt64Coin(vaultDenom, 100)
	partialWithdrawAmount := sdk.NewInt64Coin(vaultDenom, 50)

	suite.CreateVault(vaultDenom, types.StrategyTypes{types.STRATEGY_TYPE_HARD}, false, nil)

	acc := suite.CreateAccount(sdk.NewCoins(startBalance), 0)

	suite.SeedPosition(acc.GetAddress(), depositAmount)

	_, err := suite.Keeper.Withdraw(suite.Ctx, acc.GetAddress(), partialWithdrawAmount, types.STRATEGY_TYPE_HARD)
	suite.Require().NoError(err)

	suite.AccountBalanceEqual(
		acc.GetAddress(),
		sdk.NewCoins(startBalance.Sub(depositAmount).Add(partialWithdrawAmount)),
	)

	// Second withdraw for remaining 50
	_, err = suite.Keeper.Withdraw(suite.Ctx, acc.GetAddress(), partialWithdrawAmount, types.STRATEGY_TYPE_HARD)
	suite.Require().NoError(err)

	// No more balance to withdraw
	_, err = suite.Keeper.Withdraw(suite.Ctx, acc.GetAddress(), partialWithdrawAmount, types.STRATEGY_TYPE_HARD)
	suite.Require().Error(err)
	suite.Require().ErrorIs(err, types.ErrVaultRecordNotFound, "vault record should be deleted after no more supplied")

	// No net changes in balances
	suite.AccountBalanceEqual(
		acc.GetAddress(),
		sdk.NewCoins(startBalance),
	)

	suite.ModuleAccountBalanceEqual(
		sdk.NewCoins(),
	)
}

func (suite *withdrawTestSuite) TestWithdraw_bKava() {
	vaultDenom := "bkava"
	coinDenom := testutil.TestBkavaDenoms[0]

	startBalance := sdk.NewInt64Coin(coinDenom, 1000)
	depositAmount := sdk.NewInt64Coin(coinDenom, 100)

	acc1 := suite.CreateAccount(sdk.NewCoins(startBalance), 0)

	// vault denom is only "bkava" which has it's own special handler
	suite.CreateVault(
		vaultDenom,
		types.StrategyTypes{types.STRATEGY_TYPE_SAVINGS},
		false,
		[]sdk.AccAddress{},
	)

	suite.SeedPosition(acc1.GetAddress(), depositAmount)

	_, err := suite.Keeper.Withdraw(suite.Ctx, acc1.GetAddress(), depositAmount, types.STRATEGY_TYPE_SAVINGS)
	suite.Require().NoError(
		err,
		"should be able to withdraw bkava derivative denom from bkava vault",
	)
}

func (suite *withdrawTestSuite) TestWithdraw_LargeIntermediateProduct() {
	suite.CreateVault("ukava", types.StrategyTypes{types.STRATEGY_TYPE_SAVINGS}, false, nil)
	// Both the quote and debit multiply two values whose product exceeds
	// 256 bits even though the final amounts fit in the SDK types.
	coin := sdk.NewCoin("ukava", sdkmath.NewIntFromBigInt(new(big.Int).Lsh(big.NewInt(1), 200)))
	owner := suite.CreateAccount(sdk.NewCoins(coin), 0).GetAddress()
	suite.SeedPosition(owner, coin)
	quote, err := suite.Keeper.GetVaultAccountValue(suite.Ctx, coin.Denom, owner)
	suite.Require().NoError(err)
	suite.Equal(coin, quote)
	paid, err := suite.Keeper.Withdraw(suite.Ctx, owner, quote, types.STRATEGY_TYPE_SAVINGS)
	suite.Require().NoError(err)
	suite.Equal(coin, paid)
	suite.AccountBalanceEqual(owner, sdk.NewCoins(coin))
}

func (suite *withdrawTestSuite) TestWithdraw_OneBKAVAUnit() {
	suite.CreateVault("bkava", types.StrategyTypes{types.STRATEGY_TYPE_SAVINGS}, false, nil)
	denom := testutil.TestBkavaDenoms[0]
	coin := sdk.NewInt64Coin(denom, 1)
	owner := suite.CreateAccount(sdk.NewCoins(coin.Add(coin)), 0).GetAddress()
	suite.SeedPosition(owner, coin.Add(coin))
	// With three assets backing two shares, withdrawing one unit costs
	// two thirds of a share, rounded up at the last decimal place.
	suite.Require().NoError(suite.App.FundModuleAccount(suite.Ctx, types.ModuleName, sdk.NewCoins(coin)))
	testutil.SeedSavingsBacking(suite.T(), suite.App, suite.Ctx, sdk.NewCoins(coin))
	suite.Ctx = suite.Ctx.WithEventManager(sdk.NewEventManager())
	paid, err := suite.Keeper.Withdraw(suite.Ctx, owner, coin, types.STRATEGY_TYPE_SAVINGS)
	suite.Require().NoError(err)
	suite.Equal(coin, paid)
	suite.AccountBalanceEqual(owner, sdk.NewCoins(coin))
	suite.Contains(suite.GetEvents(), sdk.NewEvent(types.EventTypeVaultWithdraw,
		sdk.NewAttribute(types.AttributeKeyVaultDenom, denom),
		sdk.NewAttribute(types.AttributeKeyOwner, owner.String()),
		sdk.NewAttribute(types.AttributeKeyShares, "0.666666666666666667"),
		sdk.NewAttribute(sdk.AttributeKeyAmount, "1"),
	))
	shares, found := suite.Keeper.GetVaultAccountShares(suite.Ctx, owner)
	suite.Require().True(found)
	suite.Equal(sdk.MustNewDecFromStr("1.333333333333333333"), shares.AmountOf(denom))
	paid, err = suite.Keeper.Withdraw(suite.Ctx, owner, coin.Add(coin), types.STRATEGY_TYPE_SAVINGS)
	suite.Require().NoError(err)
	suite.Equal(coin.Add(coin), paid)
	suite.AccountBalanceEqual(owner, sdk.NewCoins(sdk.NewInt64Coin(denom, 3)))
	_, found = suite.Keeper.GetVaultRecord(suite.Ctx, denom)
	suite.False(found)
}

func (suite *withdrawTestSuite) TestWithdraw_BKAVAPreservesWholeRemainders() {
	suite.CreateVault("bkava", types.StrategyTypes{types.STRATEGY_TYPE_SAVINGS}, false, nil)
	denom := testutil.TestBkavaDenoms[0]
	amount := func(n int64) sdk.Coin { return sdk.NewInt64Coin(denom, n) }
	seed := func(index int, n int64) sdk.AccAddress {
		owner := suite.CreateAccount(sdk.NewCoins(amount(n)), index).GetAddress()
		suite.SeedPosition(owner, amount(n))
		return owner
	}
	alice, bob := seed(0, 100), seed(1, 5)
	suite.Require().False(alice.Equals(bob))
	withdraw := func(owner sdk.AccAddress, n int64) {
		paid, err := suite.Keeper.Withdraw(suite.Ctx, owner, amount(n), types.STRATEGY_TYPE_SAVINGS)
		suite.Require().NoError(err)
		suite.Equal(amount(n), paid)
	}
	check := func(owner sdk.AccAddress, n int64) {
		value, err := suite.Keeper.GetVaultAccountValue(suite.Ctx, denom, owner)
		suite.Require().NoError(err)
		suite.Equal(amount(n), value)
	}
	// Alice keeps exactly one base unit. It must not be added to Bob's position.
	withdraw(alice, 99)
	check(alice, 1)
	check(bob, 5)
	withdraw(alice, 1)
	// The last holder can also redeem the rest in a second call.
	withdraw(bob, 4)
	check(bob, 1)
	withdraw(bob, 1)
	_, found := suite.Keeper.GetVaultRecord(suite.Ctx, denom)
	suite.False(found)
	assets, err := suite.Keeper.GetVaultTotalValue(suite.Ctx, denom)
	suite.Require().NoError(err)
	suite.True(assets.IsZero())
}

// A strategy can cap the request without returning an error.
type cappedSavings struct{ types.SavingsKeeper }

func (s cappedSavings) Withdraw(ctx sdk.Context, from sdk.AccAddress, coins sdk.Coins) error {
	err := s.SavingsKeeper.Withdraw(ctx, from, sdk.NewCoins(sdk.NewInt64Coin(coins[0].Denom, 1)))
	return errorsmod.Wrap(err, "capped withdrawal")
}

func (suite *withdrawTestSuite) TestWithdraw_ShortPaymentRollsBack() {
	suite.CreateVault("ukava", types.StrategyTypes{types.STRATEGY_TYPE_SAVINGS}, false, nil)
	want := sdk.NewInt64Coin("ukava", 2)
	owner := suite.CreateAccount(sdk.NewCoins(want), 0).GetAddress()
	suite.SeedPosition(owner, want)
	// There are enough unrelated funds in Earn to hide a short payment.
	suite.Require().NoError(suite.App.FundModuleAccount(suite.Ctx, types.ModuleName, sdk.NewCoins(want)))
	params, found := suite.App.GetParamsKeeper().GetSubspace(types.ModuleName)
	suite.Require().True(found)
	k := keeper.NewKeeper(suite.App.AppCodec(), suite.App.GetKVStoreKey(types.StoreKey), params,
		suite.AccountKeeper, suite.BankKeeper, suite.App.GetLiquidKeeper(), suite.HardKeeper,
		cappedSavings{suite.SavingsKeeper}, suite.App.GetDistrKeeper())
	suite.Ctx = suite.Ctx.WithEventManager(sdk.NewEventManager())
	_, err := k.Withdraw(suite.Ctx, owner, want, types.STRATEGY_TYPE_SAVINGS)
	suite.Require().ErrorIs(err, types.ErrInsufficientValue)
	suite.Empty(suite.GetEvents())
	suite.ModuleAccountBalanceEqual(sdk.NewCoins(want))
	suite.AccountBalanceEqual(owner, sdk.NewCoins())
	suite.VaultTotalValuesEqual(sdk.NewCoins(want))
	shares, found := k.GetVaultAccountShares(suite.Ctx, owner)
	suite.Require().True(found)
	suite.Equal(sdk.NewDec(2), shares.AmountOf(want.Denom))

	paid, err := suite.Keeper.Withdraw(suite.Ctx, owner, want, types.STRATEGY_TYPE_SAVINGS)
	suite.Require().NoError(err)
	suite.Equal(want, paid)
	suite.ModuleAccountBalanceEqual(sdk.NewCoins(want))
	suite.AccountBalanceEqual(owner, sdk.NewCoins(want))
}
