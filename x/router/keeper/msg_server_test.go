package keeper_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	errorsmod "cosmossdk.io/errors"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/staking"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/suite"

	"github.com/kava-labs/kava/app"
	earntestutil "github.com/kava-labs/kava/x/earn/testutil"
	earntypes "github.com/kava-labs/kava/x/earn/types"
	liquidkeeper "github.com/kava-labs/kava/x/liquid/keeper"
	liquidtestutil "github.com/kava-labs/kava/x/liquid/testutil"
	liquidtypes "github.com/kava-labs/kava/x/liquid/types"
	"github.com/kava-labs/kava/x/router/keeper"
	"github.com/kava-labs/kava/x/router/testutil"
	"github.com/kava-labs/kava/x/router/types"
)

type msgServerTestSuite struct {
	testutil.Suite

	msgServer types.MsgServer
}

func (suite *msgServerTestSuite) SetupTest() {
	suite.Suite.SetupTest()

	suite.msgServer = keeper.NewMsgServerImpl(suite.Keeper)
}

func TestMsgServerTestSuite(t *testing.T) {
	suite.Run(t, new(msgServerTestSuite))
}

func (suite *msgServerTestSuite) TestWithdrawBurn_Events() {
	user, valAddr, delegated := suite.setupDerivatives()
	// clear events from setup
	suite.Ctx = suite.Ctx.WithEventManager(sdk.NewEventManager())

	msg := types.NewMsgWithdrawBurn(
		user,
		valAddr,
		// in this setup where the validator is not slashed, the derivative amount is equal to the staked balance
		suite.NewBondCoin(delegated.Amount),
	)
	_, err := suite.msgServer.WithdrawBurn(sdk.WrapSDKContext(suite.Ctx), msg)
	suite.Require().NoError(err)

	suite.EventsContains(suite.Ctx.EventManager().Events(),
		sdk.NewEvent(sdk.EventTypeMessage,
			sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
			sdk.NewAttribute(sdk.AttributeKeySender, user.String()),
		),
	)
}

func (suite *msgServerTestSuite) TestWithdrawBurnUndelegate_Events() {
	user, valAddr, delegated := suite.setupDerivatives()
	// clear events from setup
	suite.Ctx = suite.Ctx.WithEventManager(sdk.NewEventManager())

	msg := types.NewMsgWithdrawBurnUndelegate(
		user,
		valAddr,
		// in this setup where the validator is not slashed, the derivative amount is equal to the staked balance
		suite.NewBondCoin(delegated.Amount),
	)
	msg.Validator = strings.ToUpper(msg.Validator)
	suite.Require().NoError(msg.ValidateBasic())
	_, err := suite.msgServer.WithdrawBurnUndelegate(sdk.WrapSDKContext(suite.Ctx), msg)
	suite.Require().NoError(err)

	suite.EventsContains(suite.Ctx.EventManager().Events(),
		sdk.NewEvent(sdk.EventTypeMessage,
			sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
			sdk.NewAttribute(sdk.AttributeKeySender, user.String()),
		),
	)
	unbondingTime := suite.StakingKeeper.UnbondingTime(suite.Ctx)
	completionTime := suite.Ctx.BlockTime().Add(unbondingTime)
	suite.EventsContains(suite.Ctx.EventManager().Events(),
		sdk.NewEvent(
			stakingtypes.EventTypeUnbond,
			sdk.NewAttribute(stakingtypes.AttributeKeyValidator, valAddr.String()),
			sdk.NewAttribute(sdk.AttributeKeyAmount, msg.Amount.String()),
			sdk.NewAttribute(stakingtypes.AttributeKeyCompletionTime, completionTime.Format(time.RFC3339)),
			sdk.NewAttribute(types.AttributeKeyUnbondingAmount, msg.Amount.String()),
		),
	)
}

func (suite *msgServerTestSuite) TestWithdrawBurn_FullKAVAQuote() {
	_, addrs := app.GeneratePrivKeyAddressPairs(5)
	valAccAddr, user := addrs[0], addrs[1]
	valAddr := sdk.ValAddress(valAccAddr)

	derivativeDenom := suite.setupEarnVault(valAddr)

	suite.CreateAccountWithAddress(valAccAddr, suite.NewBondCoins(sdkmath.NewInt(1e9)))
	vesting := sdkmath.NewInt(1000)
	suite.CreateVestingAccountWithAddress(user,
		suite.NewBondCoins(sdkmath.NewInt(1e9).Add(vesting)),
		suite.NewBondCoins(vesting),
	)

	// Create a slashed validator, where the delegator owns fractional tokens.
	suite.CreateNewUnbondedValidator(valAddr, sdkmath.NewInt(1e9))
	suite.CreateDelegation(valAddr, user, sdkmath.NewInt(1e9))
	staking.EndBlocker(suite.Ctx, suite.StakingKeeper)
	suite.SlashValidator(valAddr, sdk.MustNewDecFromStr("0.666666666666666667"))

	// Query the full staked balance and convert it all to derivatives
	// user technically 333_333_333.333333333333333333 staked tokens without rounding
	delegation := suite.QueryStaking_Delegation(valAddr, user)
	suite.Equal(sdkmath.NewInt(333_333_333), delegation.Balance.Amount)

	suite.seedVault(user, valAddr, delegation.Balance.Amount)

	// There should be no extractable balance left in delegation
	suite.DelegationBalanceLessThan(valAddr, user, sdkmath.NewInt(1))
	// All derivative coins should be deposited to earn
	suite.AccountBalanceOfEqual(user, derivativeDenom, sdk.ZeroInt())
	// Earn vault has all minted derivatives
	suite.VaultAccountValueEqual(user, sdk.NewInt64Coin(derivativeDenom, 999_999_998)) // 2 lost in conversion

	// Query the full kava balance of the earn deposit and convert all to a delegation
	deposit := suite.QueryEarn_VaultValue(user, "bkava")
	suite.Equal(suite.NewBondCoins(sdkmath.NewInt(333_333_332)), deposit.Value) // 1 lost due to lost shares

	msgWithdraw := types.NewMsgWithdrawBurn(
		user,
		valAddr,
		deposit.Value[0],
	)
	_, err := suite.msgServer.WithdrawBurn(sdk.WrapSDKContext(suite.Ctx), msgWithdraw)
	suite.Require().NoError(err)

	// The full ukava quote can leave bKAVA in Earn after a slash.
	suite.VaultAccountSharesEqual(user, earntypes.NewVaultShares(
		earntypes.NewVaultShare(derivativeDenom, sdk.NewDec(3)),
	))
	suite.VaultAccountValueEqual(user, sdk.NewInt64Coin(derivativeDenom, 3))
	// All withdrawn derivatives should be burned.
	suite.AccountBalanceOfEqual(user, derivativeDenom, sdk.ZeroInt())
	// The user should get back most of their original deposited balance
	suite.DelegationBalanceInDeltaBelow(valAddr, user, sdkmath.NewInt(333_333_332), sdkmath.NewInt(2))
}

func (suite *msgServerTestSuite) TestWithdrawBurnUndelegate_FullKAVAQuote() {
	_, addrs := app.GeneratePrivKeyAddressPairs(5)
	valAccAddr, user := addrs[0], addrs[1]
	valAddr := sdk.ValAddress(valAccAddr)

	derivativeDenom := suite.setupEarnVault(valAddr)

	valBalance := sdkmath.NewInt(1e9)
	suite.CreateAccountWithAddress(valAccAddr, suite.NewBondCoins(valBalance))

	// Create a slashed validator, where a future delegator will own fractional tokens.
	suite.CreateNewUnbondedValidator(valAddr, valBalance)
	staking.EndBlocker(suite.Ctx, suite.StakingKeeper)
	suite.SlashValidator(valAddr, sdk.MustNewDecFromStr("0.4")) // tokens remaining 600_000_000

	userBalance := sdkmath.NewInt(100e6)
	vesting := sdkmath.NewInt(1000)
	suite.CreateVestingAccountWithAddress(user,
		suite.NewBondCoins(userBalance.Add(vesting)),
		suite.NewBondCoins(vesting),
	)

	// Query the full vested balance and convert it all to derivatives
	balance := suite.QueryBank_SpendableBalance(user)
	suite.Equal(suite.NewBondCoins(userBalance), balance)

	// When delegation is created it will have 166_666_666.666666666666666666 shares
	// newShares = validatorShares * newTokens/validatorTokens, truncated to 18 decimals
	suite.CreateDelegation(valAddr, user, balance[0].Amount)
	suite.seedVault(user, valAddr, balance[0].Amount)

	// All spendable balance should be withdrawn
	suite.AccountSpendableBalanceEqual(user, sdk.NewCoins())
	// Since shares are newly created, the exact amount should be converted to derivatives, leaving none behind
	suite.DelegationSharesEqual(valAddr, user, sdk.ZeroDec())
	// All derivative coins should be deposited to earn
	suite.AccountBalanceOfEqual(user, derivativeDenom, sdk.ZeroInt())

	suite.VaultAccountValueEqual(user, sdk.NewInt64Coin(derivativeDenom, 166_666_666))

	// Query the full kava balance of the earn deposit and convert all to a delegation
	deposit := suite.QueryEarn_VaultValue(user, "bkava")
	suite.Equal(suite.NewBondCoins(sdkmath.NewInt(99_999_999)), deposit.Value) // 1 lost due to truncating shares to derivatives

	msgWithdraw := types.NewMsgWithdrawBurnUndelegate(
		user,
		valAddr,
		deposit.Value[0],
	)
	_, err := suite.msgServer.WithdrawBurnUndelegate(sdk.WrapSDKContext(suite.Ctx), msgWithdraw)
	suite.Require().NoError(err)

	// The full ukava quote can leave bKAVA in Earn after a slash.
	suite.VaultAccountSharesEqual(user, earntypes.NewVaultShares(
		earntypes.NewVaultShare(derivativeDenom, sdk.NewDec(2)),
	))
	suite.VaultAccountValueEqual(user, sdk.NewInt64Coin(derivativeDenom, 2))
	// All withdrawn derivatives should be burned.
	suite.AccountBalanceOfEqual(user, derivativeDenom, sdk.ZeroInt())
	// Undelegating removes all shares created by the burn.
	suite.DelegationSharesEqual(valAddr, user, sdk.ZeroDec())
	// User should have most of their original balance back in an unbonding delegation
	suite.UnbondingDelegationInDeltaBelow(valAddr, user, userBalance, sdkmath.NewInt(2))
}

func (suite *msgServerTestSuite) setupValidatorAndDelegation() (sdk.AccAddress, sdk.ValAddress, sdkmath.Int) {
	_, addrs := app.GeneratePrivKeyAddressPairs(5)
	valAccAddr, user := addrs[0], addrs[1]
	valAddr := sdk.ValAddress(valAccAddr)

	balance := sdkmath.NewInt(1e9)

	suite.CreateAccountWithAddress(valAccAddr, suite.NewBondCoins(balance))
	suite.CreateAccountWithAddress(user, suite.NewBondCoins(balance))

	suite.CreateNewUnbondedValidator(valAddr, balance)
	suite.CreateDelegation(valAddr, user, balance)
	staking.EndBlocker(suite.Ctx, suite.StakingKeeper)
	return user, valAddr, balance
}

func (suite *msgServerTestSuite) setupEarnVault(valAddr sdk.ValAddress) string {
	suite.CreateVault("bkava", earntypes.StrategyTypes{earntypes.STRATEGY_TYPE_SAVINGS}, false, nil)
	return fmt.Sprintf("bkava-%s", valAddr)
}

func (suite *msgServerTestSuite) setupDerivatives() (sdk.AccAddress, sdk.ValAddress, sdk.Coin) {
	user, valAddr, delegation := suite.setupValidatorAndDelegation()
	suite.setupEarnVault(valAddr)

	return user, valAddr, suite.seedVault(user, valAddr, delegation)
}

func (suite *msgServerTestSuite) seedVault(user sdk.AccAddress, validator sdk.ValAddress, tokens sdkmath.Int) sdk.Coin {
	coin := liquidtestutil.SeedDerivative(suite.T(), suite.App, suite.Ctx, user, validator, tokens)
	earntestutil.SeedPosition(suite.T(), suite.App, suite.Ctx, user, coin)
	return coin
}

// Simulate staking returning success without adding to the unbonding balance.
type zeroUnbonding struct{ liquidtypes.StakingKeeper }

func (zeroUnbonding) Undelegate(ctx sdk.Context, _ sdk.AccAddress, _ sdk.ValAddress, _ sdk.Dec) (time.Time, error) {
	return ctx.BlockTime(), nil
}

func (suite *msgServerTestSuite) TestWithdrawBurnUndelegate_MergedEntry() {
	user, validator, balance := suite.setupDerivatives()
	suite.SlashValidator(validator, sdk.MustNewDecFromStr("0.2"))
	exit := func(server types.MsgServer, amount int64) error {
		msg := types.NewMsgWithdrawBurnUndelegate(user, validator, suite.NewBondCoin(sdkmath.NewInt(amount)))
		_, err := server.WithdrawBurnUndelegate(sdk.WrapSDKContext(suite.Ctx), msg)
		return errorsmod.Wrap(err, "withdraw and undelegate")
	}

	// 50 bKAVA convert exactly to 40 staking tokens.
	suite.Require().NoError(exit(suite.msgServer, 40))
	previous, found := suite.StakingKeeper.GetUnbondingDelegation(suite.Ctx, user, validator)
	suite.Require().True(found)
	suite.Require().Len(previous.Entries, 1)
	suite.Require().Equal(sdkmath.NewInt(40), previous.Entries[0].Balance)
	remaining := balance.SubAmount(sdkmath.NewInt(50))
	suite.Ctx = suite.Ctx.WithEventManager(sdk.NewEventManager())

	// A nonempty unbonding delegation cannot by itself prove a new payment.
	liquid := liquidkeeper.NewDefaultKeeper(
		suite.App.AppCodec(), suite.App.GetAccountKeeper(), suite.BankKeeper, zeroUnbonding{suite.StakingKeeper},
	)
	stalled := keeper.NewKeeper(&suite.EarnKeeper, liquid)
	suite.Require().ErrorIs(exit(keeper.NewMsgServerImpl(stalled), 2), types.ErrZeroUnbondingAmount)
	suite.Empty(suite.Ctx.EventManager().Events())
	after, found := suite.StakingKeeper.GetUnbondingDelegation(suite.Ctx, user, validator)
	suite.True(found)
	suite.Equal(previous, after)
	suite.VaultAccountValueEqual(user, remaining)
	suite.Equal(remaining, suite.BankKeeper.GetSupply(suite.Ctx, remaining.Denom))
	suite.DelegationSharesEqual(validator, user, sdk.ZeroDec())

	// Both restored shares now reach staking. The SDK merges one more ukava
	// into the existing entry, and the receipt reports only the increase.
	suite.Require().NoError(exit(suite.msgServer, 2))
	after, found = suite.StakingKeeper.GetUnbondingDelegation(suite.Ctx, user, validator)
	suite.Require().True(found)
	suite.Require().Len(after.Entries, 1)
	expected := previous.Entries[0]
	expected.Balance = expected.Balance.AddRaw(1)
	expected.InitialBalance = expected.InitialBalance.AddRaw(1)
	suite.Equal(expected, after.Entries[0])
	remaining = remaining.SubAmount(sdkmath.NewInt(2))
	suite.VaultAccountValueEqual(user, remaining)
	suite.Equal(remaining, suite.BankKeeper.GetSupply(suite.Ctx, remaining.Denom))
	suite.DelegationSharesEqual(validator, user, sdk.ZeroDec())
	suite.EventsContains(suite.Ctx.EventManager().Events(), sdk.NewEvent(
		stakingtypes.EventTypeUnbond,
		sdk.NewAttribute(stakingtypes.AttributeKeyValidator, validator.String()),
		sdk.NewAttribute(sdk.AttributeKeyAmount, "2ukava"),
		sdk.NewAttribute(stakingtypes.AttributeKeyCompletionTime, expected.CompletionTime.Format(time.RFC3339)),
		sdk.NewAttribute(types.AttributeKeyUnbondingAmount, "1ukava"),
	))
}

func (suite *msgServerTestSuite) TestWithdrawBurn_RejectZeroStake() {
	user, validator, balance := suite.setupDerivatives()
	suite.SlashValidator(validator, sdk.MustNewDecFromStr("0.2"))
	suite.Ctx = suite.Ctx.WithEventManager(sdk.NewEventManager())
	ctx := sdk.WrapSDKContext(suite.Ctx)
	one := suite.NewBondCoin(sdkmath.OneInt())

	_, err := suite.msgServer.WithdrawBurn(ctx, types.NewMsgWithdrawBurn(user, validator, one))
	suite.Require().ErrorIs(err, liquidtypes.ErrUntransferableShares)
	_, err = suite.msgServer.WithdrawBurnUndelegate(ctx, types.NewMsgWithdrawBurnUndelegate(user, validator, one))
	suite.Require().ErrorIs(err, liquidtypes.ErrUntransferableShares)
	suite.Empty(suite.Ctx.EventManager().Events())
	suite.VaultAccountValueEqual(user, balance)
	suite.Equal(balance, suite.BankKeeper.GetSupply(suite.Ctx, balance.Denom))
	suite.DelegationSharesEqual(validator, user, sdk.ZeroDec())
}

func (suite *msgServerTestSuite) TestWithdrawBurnUndelegate_ActualAmounts() {
	user, validator, balance := suite.setupDerivatives()
	suite.SlashValidator(validator, sdk.MustNewDecFromStr("0.2"))
	suite.Ctx = suite.Ctx.WithEventManager(sdk.NewEventManager())
	requested := suite.NewBondCoin(sdkmath.NewInt(3))
	msg := types.NewMsgWithdrawBurnUndelegate(user, validator, requested)
	_, err := suite.msgServer.WithdrawBurnUndelegate(sdk.WrapSDKContext(suite.Ctx), msg)
	suite.Require().NoError(err)

	// The requested three tokens convert to three whole derivatives, which
	// return two staking tokens. The public event must describe both.
	ubd, found := suite.StakingKeeper.GetUnbondingDelegation(suite.Ctx, user, validator)
	suite.Require().True(found)
	suite.Require().Len(ubd.Entries, 1)
	paid := suite.NewBondCoin(ubd.Entries[0].Balance)
	suite.Equal(sdkmath.NewInt(2), paid.Amount)
	burned := balance.Sub(suite.BankKeeper.GetSupply(suite.Ctx, balance.Denom))
	suite.Equal(sdkmath.NewInt(3), burned.Amount)
	suite.EventsContains(suite.Ctx.EventManager().Events(), sdk.NewEvent(
		stakingtypes.EventTypeUnbond,
		sdk.NewAttribute(stakingtypes.AttributeKeyValidator, msg.Validator),
		sdk.NewAttribute(sdk.AttributeKeyAmount, requested.String()),
		sdk.NewAttribute(stakingtypes.AttributeKeyCompletionTime, ubd.Entries[0].CompletionTime.Format(time.RFC3339)),
		sdk.NewAttribute(types.AttributeKeyUnbondingAmount, paid.String()),
	))
}
