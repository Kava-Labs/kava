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
	liquidtestutil "github.com/kava-labs/kava/x/liquid/testutil"
	"github.com/kava-labs/kava/x/liquid/types"
)

// Compare each burn with the old bank and staking sequence from identical
// inputs. A previous burn can change the old exchange rate, so fork anew
// before each comparison, including the second half of a split.
func (suite *KeeperTestSuite) TestBurnDerivative_SDKVesting() {
	_, addrs := app.GeneratePrivKeyAddressPairs(2)
	val, holder := sdk.ValAddress(addrs[0]), addrs[1]
	backer := authtypes.NewModuleAddress(types.ModuleAccountName)
	denom := suite.Keeper.GetLiquidStakingTokenDenom(val)
	suite.CreateAccountWithAddress(addrs[0], suite.NewBondCoins(i(14_999_995)))
	suite.CreateNewUnbondedValidator(val, i(14_999_995))
	suite.AddCoinsToModule(types.ModuleAccountName, suite.NewBondCoins(i(5)))
	suite.CreateDelegation(val, backer, i(5))
	staking.EndBlocker(suite.Ctx, suite.StakingKeeper)
	suite.SlashValidator(val, d("0.2"))

	locked := suite.NewBondCoins(i(4))
	base := suite.CreateAccountWithAddress(holder, locked.Add(c(denom, 5))).(*authtypes.BaseAccount)
	now := suite.Ctx.BlockTime().Unix()
	ak, bk := suite.App.GetAccountKeeper(), suite.BankKeeper
	for _, tc := range []struct {
		name    string
		account authtypes.AccountI
	}{
		{"base", base},
		{"delayed", vesting.NewDelayedVestingAccount(base, locked, now+100)},
		{"expired", vesting.NewDelayedVestingAccount(base, locked, now-1)},
		{"continuous", vesting.NewContinuousVestingAccount(base, locked, now-50, now+50)},
		{"permanent", vesting.NewPermanentLockedAccount(base, locked)},
		{"periodic", vesting.NewPeriodicVestingAccount(base, locked, now, vesting.Periods{{Length: 100, Amount: locked}})},
	} {
		suite.T().Run(tc.name, func(t *testing.T) {
			for _, prior := range []bool{false, true} {
				ctx, _ := suite.Ctx.CacheContext()
				ak.SetAccount(ctx, tc.account)
				if prior {
					v, ok := suite.StakingKeeper.GetValidator(ctx, val)
					require.True(t, ok)
					_, err := suite.StakingKeeper.Delegate(ctx, holder, i(4), stakingtypes.Unbonded, v, true)
					require.NoError(t, err)
					require.True(t, bk.GetBalance(ctx, holder, "ukava").IsZero())
				}
				for _, burns := range [][]int64{{5}, {2, 3}, {3, 2}} {
					actual, _ := ctx.CacheContext()
					for _, n := range burns {
						reference, _ := actual.CacheContext()
						coin := c(denom, n)
						coins := sdk.NewCoins(coin)
						require.NoError(t, bk.SendCoinsFromAccountToModule(reference, holder, types.ModuleAccountName, coins))
						require.NoError(t, bk.BurnCoins(reference, types.ModuleAccountName, coins))
						liquidtestutil.TransferDelegation(t, suite.App, reference, val, backer, holder, sdk.NewDec(n))

						shares, err := suite.Keeper.BurnDerivative(actual, holder, val, coin)
						require.NoError(t, err)
						require.Equal(t, sdk.NewDec(n), shares)
						require.Equal(t, ak.GetAccount(reference, holder), ak.GetAccount(actual, holder))
						require.Equal(t, bk.GetAllBalances(reference, holder), bk.GetAllBalances(actual, holder))
						require.Equal(t, bk.LockedCoins(reference, holder), bk.LockedCoins(actual, holder))
						require.Equal(t, bk.SpendableCoins(reference, holder), bk.SpendableCoins(actual, holder))
					}
				}
			}
		})
	}
}
