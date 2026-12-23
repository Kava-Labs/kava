package testutil

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authkeeper "github.com/cosmos/cosmos-sdk/x/auth/keeper"
	bankkeeper "github.com/cosmos/cosmos-sdk/x/bank/keeper"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/x/liquid/keeper"
	"github.com/kava-labs/kava/x/liquid/types"
)

// TestApp allows the app's own tests to use the same historical fixtures.
type TestApp interface {
	GetLiquidKeeper() keeper.Keeper
	GetAccountKeeper() authkeeper.AccountKeeper
	GetBankKeeper() bankkeeper.Keeper
	GetStakingKeeper() *stakingkeeper.Keeper
	FundAccount(sdk.Context, sdk.AccAddress, sdk.Coins) error
}

// SeedDerivative backs a pre-existing bKAVA balance with part of the owner's
// delegation. Test funding supplies the coins without giving Liquid mint authority.
func SeedDerivative(
	t testing.TB, chain TestApp, ctx sdk.Context,
	owner sdk.AccAddress, validator sdk.ValAddress, tokens sdkmath.Int,
) sdk.Coin {
	t.Helper()
	liquid := chain.GetLiquidKeeper()
	amount, shares, err := liquid.CalculateDerivativeSharesFromTokens(ctx, owner, validator, tokens)
	require.NoError(t, err)
	account := chain.GetAccountKeeper().GetModuleAccount(ctx, types.ModuleAccountName)
	TransferDelegation(t, chain, ctx, validator, owner, account.GetAddress(), shares)
	coin := sdk.NewCoin(liquid.GetLiquidStakingTokenDenom(validator), amount)
	require.NoError(t, chain.FundAccount(ctx, owner, sdk.NewCoins(coin)))
	return coin
}

// TransferDelegation reproduces the old whole-token round trip for pre-upgrade
// fixtures and as a reference for the SDK's vesting bookkeeping.
func TransferDelegation(
	t testing.TB, chain TestApp, ctx sdk.Context,
	val sdk.ValAddress, from, to sdk.AccAddress, shares sdk.Dec,
) {
	t.Helper()
	sk, bk := chain.GetStakingKeeper(), chain.GetBankKeeper()
	validator, found := sk.GetValidator(ctx, val)
	require.True(t, found)
	amount, err := sk.Unbond(ctx, from, val, shares)
	require.NoError(t, err)
	require.True(t, amount.IsPositive())
	coins := sdk.NewCoins(sdk.NewCoin(sk.BondDenom(ctx), amount))
	if validator.IsBonded() {
		err := bk.SendCoinsFromModuleToModule(ctx, stakingtypes.BondedPoolName, stakingtypes.NotBondedPoolName, coins)
		require.NoError(t, err)
	}
	require.NoError(t, bk.UndelegateCoinsFromModuleToAccount(ctx, stakingtypes.NotBondedPoolName, from, coins))
	require.NoError(t, bk.SendCoins(ctx, from, to, coins))
	validator, found = sk.GetValidator(ctx, val)
	require.True(t, found)
	_, err = sk.Delegate(ctx, to, amount, stakingtypes.Unbonded, validator, true)
	require.NoError(t, err)
}
