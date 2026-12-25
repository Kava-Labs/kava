package keeper_test

import (
	"strings"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	gov "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/cosmos/cosmos-sdk/x/staking"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/liquid/keeper"
	"github.com/kava-labs/kava/x/liquid/types"
)

// Splitting a burn preserves all shares. Vesting still tracks whole tokens per burn.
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

	// Tally counts the holder's bKAVA and direct delegation separately.
	// The two pieces can each round down until the whole position is restored.
	checkVotes := func(t *testing.T, ctx sdk.Context, yes string) {
		t.Helper()
		check, _ := ctx.CacheContext()
		gk := suite.App.GetGovKeeper()
		gk.SetVote(check, gov.NewVote(1, holder, gov.NewNonSplitVoteOption(gov.OptionYes), ""))
		gk.SetVote(check, gov.NewVote(1, operator, gov.NewNonSplitVoteOption(gov.OptionNo), ""))
		_, _, counts := gk.Tally(check, gov.Proposal{Id: 1})
		require.Equal(t, yes, counts.YesCount)
		require.Equal(t, "15999996", counts.NoCount)
	}
	checkVotes(suite.T(), suite.Ctx, "4")
	for _, tc := range []struct {
		name  string
		burns []int64
		free  int64
	}{
		{"whole", []int64{5}, 2},
		{"two then three", []int64{2, 3}, 1},
		{"three then two", []int64{3, 2}, 1},
	} {
		suite.T().Run(tc.name, func(t *testing.T) {
			ctx, _ := suite.Ctx.CacheContext()
			total := sdk.ZeroDec()
			for _, n := range tc.burns {
				received, err := suite.Keeper.BurnDerivative(ctx, holder, val, c(denom, n))
				require.NoError(t, err)
				require.Equal(t, sdk.NewDec(n), received)
				total = total.Add(received)
				suite.checkInvariants(t, ctx)
				if total.LT(sdk.NewDec(5)) {
					checkVotes(t, ctx, "3")
				}
			}
			require.Equal(t, sdk.NewDec(5), total)
			checkVotes(t, ctx, "4")
			user, found := suite.StakingKeeper.GetDelegation(ctx, holder, val)
			require.True(t, found)
			require.Equal(t, total, user.Shares)
			_, found = suite.StakingKeeper.GetDelegation(ctx, backer, val)
			require.False(t, found)
			require.True(t, suite.BankKeeper.GetSupply(ctx, denom).IsZero())
			validator, found := suite.StakingKeeper.GetValidator(ctx, val)
			require.True(t, found)
			require.Equal(t, i(16_000_000), validator.Tokens)
			require.Equal(t, sdk.NewDec(20_000_000), validator.DelegatorShares)
			otherDel, found := suite.StakingKeeper.GetDelegation(ctx, other, val)
			require.True(t, found)
			require.Equal(t, sdk.NewDec(5_000_000), otherDel.Shares)
			account := suite.App.GetAccountKeeper().GetAccount(ctx, holder).(*vesting.PeriodicVestingAccount)
			require.Equal(t, locked, account.DelegatedVesting)
			require.Equal(t, suite.NewBondCoins(i(tc.free)), account.DelegatedFree)
			require.Equal(t, locked, suite.BankKeeper.SpendableCoins(ctx, holder))

			// Normal staking pays three ukava for either a partial exit or
			// a full exit after another slash. Until vesting ends the SDK
			// releases delegated free amounts first.
			for _, slashAgain := range []bool{false, true} {
				child, _ := ctx.CacheContext()
				child = child.WithBlockHeight(ctx.BlockHeight() + 1)
				if slashAgain {
					cons, err := validator.GetConsAddr()
					require.NoError(t, err)
					power := suite.StakingKeeper.TokensToConsensusPower(child, validator.Tokens)
					suite.StakingKeeper.Slash(child, cons, child.BlockHeight(), power, d("0.25"))
				}
				msg := stakingtypes.NewMsgUndelegate(holder, val, suite.NewBondCoin(i(3)))
				_, err := suite.App.MsgServiceRouter().Handler(msg)(child, msg)
				require.NoError(t, err)
				left, found := suite.StakingKeeper.GetDelegation(child, holder, val)
				require.Equal(t, !slashAgain, found)
				if found {
					require.Equal(t, d("1.25"), left.Shares)
				}
				pending, ok := suite.StakingKeeper.GetUnbondingDelegation(child, holder, val)
				require.True(t, ok)
				require.Len(t, pending.Entries, 1)
				require.Equal(t, i(3), pending.Entries[0].Balance)
				done := child.WithBlockTime(pending.Entries[0].CompletionTime)
				staking.EndBlocker(done, suite.StakingKeeper)
				suite.checkInvariants(t, done)
				after := suite.App.GetAccountKeeper().GetAccount(done, holder).(*vesting.PeriodicVestingAccount)
				require.NoError(t, after.Validate())
				require.Equal(t, suite.NewBondCoins(i(5)), suite.BankKeeper.GetAllBalances(done, holder))
				require.Equal(t, suite.NewBondCoins(i(2+tc.free)), suite.BankKeeper.SpendableCoins(done, holder))
				expired := done.WithBlockTime(time.Unix(after.EndTime, 0))
				require.Equal(t, suite.NewBondCoins(i(5)), suite.BankKeeper.SpendableCoins(expired, holder))
			}
		})
	}
}

// The last delegation changes owners. Only a subsequent SDK undelegation
// may remove the unbonded validator and begin the holder's waiting period.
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

	// The wallet route must reach the same final state and wait for the
	// normal maturity even when unbonding removes the last validator shares.
	wallet, _ := ctx.CacheContext()
	credit, done, err := suite.Keeper.BurnUndelegate(wallet, holder, val, coin)
	suite.Require().NoError(err)
	suite.Equal(coin.Amount, credit)
	suite.Equal(wallet.BlockTime().Add(suite.StakingKeeper.UnbondingTime(wallet)), done)
	_, found = suite.StakingKeeper.GetValidator(wallet, val)
	suite.False(found)
	suite.True(suite.BankKeeper.GetSupply(wallet, coin.Denom).IsZero())
	suite.checkInvariants(suite.T(), wallet)
	staking.EndBlocker(wallet.WithBlockTime(done.Add(-1)), suite.StakingKeeper)
	suite.Empty(suite.BankKeeper.GetAllBalances(wallet, holder))
	staking.EndBlocker(wallet.WithBlockTime(done), suite.StakingKeeper)
	suite.Equal(suite.NewBondCoins(credit), suite.BankKeeper.GetAllBalances(wallet, holder))
	suite.checkInvariants(suite.T(), wallet.WithBlockTime(done))

	received, err := suite.Keeper.BurnDerivative(ctx, holder, val, coin)
	suite.Require().NoError(err)
	suite.Equal(shares, received)
	after, found := suite.StakingKeeper.GetValidator(ctx, val)
	suite.Require().True(found)
	suite.Equal(before, after)
	suite.DelegationSharesEqual(val, backer, sdk.ZeroDec())
	suite.DelegationSharesEqual(val, holder, shares)
	suite.AccountBalanceEqual(holder, sdk.NewCoins())
	suite.True(suite.BankKeeper.GetSupply(ctx, coin.Denom).IsZero())
	suite.checkInvariants(suite.T(), ctx)

	maturity, err := suite.StakingKeeper.Undelegate(ctx, holder, val, received)
	suite.Require().NoError(err)
	suite.Equal(ctx.BlockTime().Add(suite.StakingKeeper.UnbondingTime(ctx)), maturity)
	_, found = suite.StakingKeeper.GetValidator(ctx, val)
	suite.False(found)
	suite.checkInvariants(suite.T(), ctx)
	staking.EndBlocker(ctx.WithBlockTime(maturity.Add(-1)), suite.StakingKeeper)
	suite.AccountBalanceEqual(holder, sdk.NewCoins())
	staking.EndBlocker(ctx.WithBlockTime(maturity), suite.StakingKeeper)
	suite.AccountBalanceEqual(holder, suite.NewBondCoins(coin.Amount))
	suite.checkInvariants(suite.T(), ctx.WithBlockTime(maturity))
}

func (suite *KeeperTestSuite) TestBurnUndelegate_PartialAfterSlash() {
	_, addrs := app.GeneratePrivKeyAddressPairs(2)
	operator, holder := addrs[0], addrs[1]
	val := sdk.ValAddress(operator)
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	denom := suite.Keeper.GetLiquidStakingTokenDenom(val)
	suite.CreateAccountWithAddress(operator, suite.NewBondCoins(i(14_999_995)))
	suite.CreateNewUnbondedValidator(val, i(14_999_995))
	suite.AddCoinsToModule(types.ModuleAccountName, suite.NewBondCoins(i(5)))
	suite.CreateDelegation(val, backer, i(5))
	ctx := suite.Ctx
	staking.EndBlocker(ctx, suite.StakingKeeper)
	suite.SlashValidator(val, d("0.2"))
	suite.CreateAccountWithAddress(holder, suite.NewBondCoins(i(2)).Add(c(denom, 5)))
	prior := suite.CreateDelegation(val, holder, i(2))
	suite.Require().Equal(d("2.5"), prior)
	server := keeper.NewMsgServerImpl(suite.Keeper)
	// A single full unbonding at this rate credits four whole tokens.
	whole, _ := ctx.CacheContext()
	credit, _, err := suite.Keeper.BurnUndelegate(whole, holder, val, c(denom, 5))
	suite.Require().NoError(err)
	suite.Equal(i(4), credit)
	ctx = ctx.WithEventManager(sdk.NewEventManager())
	exit := func(n int64) (*types.MsgBurnUndelegateResponse, error) {
		msg := types.NewMsgBurnUndelegate(holder, val, c(denom, n))
		msg.Validator = strings.ToUpper(msg.Validator)
		return server.BurnUndelegate(sdk.WrapSDKContext(ctx), &msg)
	}

	_, err = exit(1)
	suite.Require().ErrorIs(err, types.ErrUntransferableShares)
	suite.Empty(ctx.EventManager().Events())
	suite.AccountBalanceEqual(holder, sdk.NewCoins(c(denom, 5)))
	// The SDK rounds each unbonding independently. Both exits in this block
	// merge into one entry. The response and event report only the increase.
	for _, n := range []int64{2, 3} {
		res, err := exit(n)
		suite.Require().NoError(err)
		paid := suite.NewBondCoin(i(n - 1))
		suite.Equal(paid, res.UnbondingAmount)
		suite.Equal(ctx.BlockTime().Add(suite.StakingKeeper.UnbondingTime(ctx)), res.CompletionTime)
		suite.EventsContains(ctx.EventManager().Events(), sdk.NewEvent(stakingtypes.EventTypeUnbond,
			sdk.NewAttribute(stakingtypes.AttributeKeyValidator, val.String()),
			sdk.NewAttribute(sdk.AttributeKeyAmount, paid.String()),
			sdk.NewAttribute(stakingtypes.AttributeKeyCompletionTime, res.CompletionTime.Format(time.RFC3339)),
			sdk.NewAttribute(types.AttributeKeyUnbondingAmount, paid.String()),
		))
		suite.DelegationSharesEqual(val, holder, prior)
		suite.checkInvariants(suite.T(), ctx)
	}
	ubd, found := suite.StakingKeeper.GetUnbondingDelegation(ctx, holder, val)
	suite.Require().True(found)
	suite.Require().Len(ubd.Entries, 1)
	suite.Equal(i(3), ubd.Entries[0].Balance)
	suite.True(suite.BankKeeper.GetSupply(ctx, denom).IsZero())
	suite.DelegationSharesEqual(val, backer, sdk.ZeroDec())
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
