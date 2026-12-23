package keeper_test

import (
	"errors"
	"fmt"
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	bankkeeper "github.com/cosmos/cosmos-sdk/x/bank/keeper"
	distrkeeper "github.com/cosmos/cosmos-sdk/x/distribution/keeper"
	"github.com/cosmos/cosmos-sdk/x/staking"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/liquid/keeper"
	"github.com/kava-labs/kava/x/liquid/types"
)

var (
	d = sdk.MustNewDecFromStr
	i = sdkmath.NewInt
	c = sdk.NewInt64Coin
)

func (suite *KeeperTestSuite) checkInvariants(t *testing.T, ctx sdk.Context) {
	t.Helper()
	for _, invariant := range []sdk.Invariant{
		stakingkeeper.AllInvariants(suite.StakingKeeper),
		distrkeeper.AllInvariants(suite.App.GetDistrKeeper()),
		bankkeeper.NonnegativeBalanceInvariant(suite.BankKeeper),
		bankkeeper.TotalSupply(suite.BankKeeper),
	} {
		check, _ := ctx.CacheContext()
		msg, broken := invariant(check)
		require.False(t, broken, msg)
	}
}

func (suite *KeeperTestSuite) TestBurnDerivative_ValidatorStates() {
	_, addrs := app.GeneratePrivKeyAddressPairs(2)
	operator, holder := addrs[0], addrs[1]
	val := sdk.ValAddress(operator)
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	coin := c(suite.Keeper.GetLiquidStakingTokenDenom(val), 1_000_000)
	for _, tc := range []struct {
		name   string
		status stakingtypes.BondStatus
		jailed bool
	}{
		{"bonded", stakingtypes.Bonded, false},
		{"unbonded", stakingtypes.Unbonded, false},
		{"jailed", stakingtypes.Unbonding, true},
	} {
		suite.Run(tc.name, func() {
			suite.SetupTest()
			ctx := suite.Ctx
			sk := suite.StakingKeeper
			suite.CreateAccountWithAddress(operator, suite.NewBondCoins(i(1e9)))
			v := suite.CreateNewUnbondedValidator(val, i(1e9))
			cons, err := v.GetConsAddr()
			suite.Require().NoError(err)
			suite.CreateAccountWithAddress(holder, sdk.NewCoins(coin).Add(suite.NewBondCoin(i(2e6))))
			suite.AddCoinsToModule(types.ModuleAccountName, suite.NewBondCoins(i(1e9)))
			suite.CreateDelegation(val, backer, i(1e9))
			prior := suite.CreateDelegation(val, holder, i(2e6))
			if tc.status != stakingtypes.Unbonded {
				staking.EndBlocker(ctx, sk)
			}
			if tc.jailed {
				sk.Jail(ctx, cons)
				staking.EndBlocker(ctx, sk)
			}

			before, found := sk.GetValidator(ctx, val)
			suite.Require().True(found)
			suite.Require().Equal(tc.status, before.Status)
			suite.Require().Equal(tc.jailed, before.Jailed)
			power := sk.GetLastValidatorPower(ctx, val)
			bonded := sk.GetBondedPool(ctx).GetAddress()
			unbonded := sk.GetNotBondedPool(ctx).GetAddress()
			bondedBalance := suite.BankKeeper.GetAllBalances(ctx, bonded)
			unbondedBalance := suite.BankKeeper.GetAllBalances(ctx, unbonded)

			received, err := suite.Keeper.BurnDerivative(ctx, holder, val, coin)
			suite.Require().NoError(err)
			suite.Equal(sdk.NewDecFromInt(coin.Amount), received)
			suite.DelegationSharesEqual(val, backer, sdk.NewDec(1e9).Sub(received))
			suite.DelegationSharesEqual(val, holder, prior.Add(received))
			suite.DelegationSharesEqual(val, operator, sdk.NewDec(1e9))
			after, found := sk.GetValidatorByConsAddr(ctx, cons)
			suite.Require().True(found)
			suite.Equal(before, after)
			suite.Equal(power, sk.GetLastValidatorPower(ctx, val))
			suite.AccountBalanceEqual(bonded, bondedBalance)
			suite.AccountBalanceEqual(unbonded, unbondedBalance)
			suite.AccountBalanceEqual(holder, sdk.NewCoins())
			_, found = sk.GetUnbondingDelegation(ctx, holder, val)
			suite.False(found)
			suite.checkInvariants(suite.T(), ctx)
		})
	}
}

func (suite *KeeperTestSuite) TestBurnDerivative_InvalidBacking() {
	_, addrs := app.GeneratePrivKeyAddressPairs(2)
	val, holder := sdk.ValAddress(addrs[0]), addrs[1]
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	denom := suite.Keeper.GetLiquidStakingTokenDenom(val)
	coin := c(denom, 1_000_000)
	suite.CreateAccountWithAddress(holder, sdk.NewCoins(coin))
	suite.CreateAccountWithAddress(addrs[0], suite.NewBondCoins(i(1e9)))
	suite.CreateNewUnbondedValidator(val, i(1e9))
	suite.AddCoinsToModule(types.ModuleAccountName, suite.NewBondCoins(coin.Amount))
	ctx := suite.Ctx.WithEventManager(sdk.NewEventManager())
	for _, amount := range []sdkmath.Int{{}, i(-1), i(0)} {
		_, err := suite.Keeper.BurnDerivative(ctx, holder, val, sdk.Coin{Denom: denom, Amount: amount})
		suite.ErrorIs(err, types.ErrUntransferableShares)
	}
	_, err := suite.Keeper.BurnDerivative(ctx, holder, val, coin)
	suite.ErrorIs(err, types.ErrNoDelegatorForAddress)
	suite.Empty(ctx.EventManager().Events())

	suite.CreateDelegation(val, backer, coin.Amount)
	staking.EndBlocker(suite.Ctx, suite.StakingKeeper)
	suite.SlashValidator(val, sdk.OneDec())
	ctx = suite.Ctx.WithEventManager(sdk.NewEventManager())
	_, err = suite.Keeper.BurnDerivative(ctx, holder, val, coin)
	suite.ErrorIs(err, types.ErrUntransferableShares)
	suite.Empty(ctx.EventManager().Events())
	suite.DelegationSharesEqual(val, backer, sdk.NewDecFromInt(coin.Amount))
	suite.DelegationSharesEqual(val, holder, sdk.ZeroDec())
	suite.Equal(coin, suite.BankKeeper.GetSupply(ctx, denom))
	suite.AccountBalanceEqual(holder, sdk.NewCoins(coin))
}

func (suite *KeeperTestSuite) TestBurnDerivative_SelfDelegation() {
	_, addrs := app.GeneratePrivKeyAddressPairs(1)
	holder := addrs[0]
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	val := sdk.ValAddress(backer)
	coin := c(suite.Keeper.GetLiquidStakingTokenDenom(val), 1)
	suite.AddCoinsToModule(types.ModuleAccountName, suite.NewBondCoins(i(1e6)))
	suite.CreateNewUnbondedValidator(val, i(1e6))
	suite.CreateAccountWithAddress(holder, sdk.NewCoins(coin))

	_, err := suite.Keeper.BurnDerivative(suite.Ctx, holder, val, coin)
	suite.ErrorIs(err, types.ErrSelfDelegationBelowMinimum)
	suite.DelegationSharesEqual(val, backer, sdk.NewDec(1e6))
	suite.AccountBalanceEqual(holder, sdk.NewCoins(coin))
}

func (suite *KeeperTestSuite) TestBurnDerivative_LockedReceipts() {
	_, addrs := app.GeneratePrivKeyAddressPairs(2)
	val, holder := sdk.ValAddress(addrs[0]), addrs[1]
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	coin := c(suite.Keeper.GetLiquidStakingTokenDenom(val), 1_000_000)
	suite.CreateAccountWithAddress(addrs[0], suite.NewBondCoins(i(1e9)))
	suite.CreateNewUnbondedValidator(val, i(1e9))
	suite.CreateVestingAccountWithAddress(holder, sdk.NewCoins(coin.Add(coin)), sdk.NewCoins(coin))
	suite.AddCoinsToModule(types.ModuleAccountName, suite.NewBondCoins(i(2e6)))
	suite.CreateDelegation(val, backer, i(2e6))

	_, err := suite.Keeper.BurnDerivative(suite.Ctx, holder, val, coin)
	suite.Require().NoError(err)
	_, err = suite.Keeper.BurnDerivative(suite.Ctx, holder, val, coin)
	suite.ErrorIs(err, sdkerrors.ErrInsufficientFunds)
	suite.DelegationSharesEqual(val, holder, sdk.NewDec(1e6))
	suite.DelegationSharesEqual(val, backer, sdk.NewDec(1e6))
	suite.AccountBalanceEqual(holder, sdk.NewCoins(coin))
}

type failingStakingKeeper struct {
	*stakingkeeper.Keeper
	hooks stakingtypes.StakingHooks
}

func (k failingStakingKeeper) Hooks() stakingtypes.StakingHooks { return k.hooks }

type failingHooks struct {
	stakingtypes.StakingHooks
	addr sdk.AccAddress
	err  error
}

func (h failingHooks) AfterDelegationModified(ctx sdk.Context, addr sdk.AccAddress, val sdk.ValAddress) error {
	if err := h.StakingHooks.AfterDelegationModified(ctx, addr, val); err != nil {
		return fmt.Errorf("run original staking hook: %w", err)
	}
	if addr.Equals(h.addr) {
		return h.err
	}
	return nil
}

// Fail after the SDK has already modified both delegations and vesting.
func (suite *KeeperTestSuite) TestBurnDerivative_HookFailureRollsBack() {
	_, addrs := app.GeneratePrivKeyAddressPairs(2)
	val, holder := sdk.ValAddress(addrs[0]), addrs[1]
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	coin := c(suite.Keeper.GetLiquidStakingTokenDenom(val), 1_000_000)
	suite.CreateAccountWithAddress(addrs[0], suite.NewBondCoins(i(1e9)))
	suite.CreateNewUnbondedValidator(val, i(1e9))
	locked := suite.NewBondCoins(coin.Amount)
	suite.CreateVestingAccountWithAddress(holder, locked.Add(coin), locked)
	suite.AddCoinsToModule(types.ModuleAccountName, locked)
	suite.CreateDelegation(val, backer, coin.Amount)

	want := errors.New("injected hook failure")
	sk := failingStakingKeeper{suite.StakingKeeper, failingHooks{suite.StakingKeeper.Hooks(), holder, want}}
	ak := suite.App.GetAccountKeeper()
	k := keeper.NewDefaultKeeper(suite.App.AppCodec(), ak, suite.BankKeeper, sk)
	ctx := suite.Ctx.WithEventManager(sdk.NewEventManager())
	before := ak.GetAccount(ctx, holder)
	dk := suite.App.GetDistrKeeper()
	period := dk.GetValidatorCurrentRewards(ctx, val)
	start := dk.GetDelegatorStartingInfo(ctx, val, backer)
	_, err := k.BurnDerivative(ctx, holder, val, coin)
	suite.Require().ErrorIs(err, want)
	suite.Empty(ctx.EventManager().Events())
	suite.Equal(before, ak.GetAccount(ctx, holder))
	suite.Equal(period, dk.GetValidatorCurrentRewards(ctx, val))
	suite.Equal(start, dk.GetDelegatorStartingInfo(ctx, val, backer))
	suite.False(dk.HasDelegatorStartingInfo(ctx, val, holder))
	suite.DelegationSharesEqual(val, holder, sdk.ZeroDec())
	suite.DelegationSharesEqual(val, backer, sdk.NewDecFromInt(coin.Amount))
	suite.AccountBalanceEqual(holder, locked.Add(coin))
	suite.Equal(coin, suite.BankKeeper.GetSupply(ctx, coin.Denom))
	suite.checkInvariants(suite.T(), ctx)
}

// Preserve fractional backing even if outstanding supply exceeds it. Never
// round up a validator's residual shares to satisfy the next burn.
func (suite *KeeperTestSuite) TestBurnDerivative_FractionalBacking() {
	_, addrs := app.GeneratePrivKeyAddressPairs(2)
	val, holder := sdk.ValAddress(addrs[0]), addrs[1]
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	denom := suite.Keeper.GetLiquidStakingTokenDenom(val)
	suite.CreateAccountWithAddress(addrs[0], suite.NewBondCoins(i(15_000_000)))
	suite.CreateNewUnbondedValidator(val, i(15_000_000))
	staking.EndBlocker(suite.Ctx, suite.StakingKeeper)
	suite.SlashValidator(val, d("0.2"))
	suite.AddCoinsToModule(types.ModuleAccountName, suite.NewBondCoins(i(6)))
	suite.Require().Equal(d("7.5"), suite.CreateDelegation(val, backer, i(6)))
	suite.CreateAccountWithAddress(holder, sdk.NewCoins(c(denom, 8)))

	ctx := suite.Ctx.WithEventManager(sdk.NewEventManager())
	received, err := suite.Keeper.BurnDerivative(ctx, holder, val, c(denom, 7))
	suite.Require().NoError(err)
	suite.Equal(sdk.NewDec(7), received)
	suite.EventsContains(ctx.EventManager().Events(), sdk.NewEvent(
		types.EventTypeBurnDerivative,
		sdk.NewAttribute(types.AttributeKeyDelegator, holder.String()),
		sdk.NewAttribute(types.AttributeKeyValidator, val.String()),
		sdk.NewAttribute(sdk.AttributeKeyAmount, c(denom, 7).String()),
		sdk.NewAttribute(types.AttributeKeySharesTransferred, received.String()),
		sdk.NewAttribute(types.AttributeKeySharesReceived, received.String()),
		sdk.NewAttribute(types.AttributeKeyDelegatedAmount, "5ukava"),
	))

	ctx = ctx.WithEventManager(sdk.NewEventManager())
	_, err = suite.Keeper.BurnDerivative(ctx, holder, val, c(denom, 1))
	suite.Require().ErrorIs(err, stakingtypes.ErrNotEnoughDelegationShares)
	suite.Empty(ctx.EventManager().Events())
	suite.DelegationSharesEqual(val, backer, d("0.5"))
	suite.DelegationSharesEqual(val, holder, received)
	suite.Equal(c(denom, 1), suite.BankKeeper.GetSupply(ctx, denom))
	suite.AccountBalanceEqual(holder, sdk.NewCoins(c(denom, 1)))
	suite.checkInvariants(suite.T(), ctx)
}
