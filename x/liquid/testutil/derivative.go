package testutil

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/liquid/types"
)

// SeedDerivative backs a pre-existing bKAVA balance with part of the owner's
// delegation. Test funding supplies the coins without giving Liquid mint authority.
func SeedDerivative(
	t testing.TB, chain app.TestApp, ctx sdk.Context,
	owner sdk.AccAddress, validator sdk.ValAddress, tokens sdkmath.Int,
) sdk.Coin {
	t.Helper()
	liquid := chain.GetLiquidKeeper()
	amount, shares, err := liquid.CalculateDerivativeSharesFromTokens(ctx, owner, validator, tokens)
	require.NoError(t, err)
	account := chain.GetAccountKeeper().GetModuleAccount(ctx, types.ModuleAccountName)
	_, err = liquid.TransferDelegation(ctx, validator, owner, account.GetAddress(), shares)
	require.NoError(t, err)
	coin := sdk.NewCoin(liquid.GetLiquidStakingTokenDenom(validator), amount)
	require.NoError(t, chain.FundAccount(ctx, owner, sdk.NewCoins(coin)))
	return coin
}
