package testutil

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/earn/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

func (suite *Suite) SeedPosition(owner sdk.AccAddress, amount sdk.Coin) {
	suite.T().Helper()
	SeedPosition(suite.T(), suite.App, suite.Ctx, owner, amount)
}

// SeedPosition sets up an existing vault position and its backing using the
// owner's test funds. Some fixtures have several owners at different share prices.
func SeedPosition(t testing.TB, chain app.TestApp, ctx sdk.Context, owner sdk.AccAddress, amount sdk.Coin) {
	t.Helper()
	earn := chain.GetEarnKeeper()
	vault, ok := earn.GetAllowedVault(ctx, amount.Denom)
	require.True(t, ok)
	shares, err := earn.ConvertToShares(ctx, amount)
	require.NoError(t, err)
	record, ok := earn.GetVaultRecord(ctx, amount.Denom)
	if !ok {
		record = types.NewVaultRecord(amount.Denom, sdk.ZeroDec())
	}
	record.TotalShares = record.TotalShares.Add(shares)
	earn.SetVaultRecord(ctx, record)
	owned, _ := earn.GetVaultAccountShares(ctx, owner)
	earn.SetVaultShareRecord(ctx, types.NewVaultShareRecord(owner, owned.Add(shares)))

	coins := sdk.NewCoins(amount)
	require.NoError(t, chain.GetBankKeeper().SendCoinsFromAccountToModule(ctx, owner, types.ModuleName, coins))
	switch vault.Strategies[0] {
	case types.STRATEGY_TYPE_HARD:
		hard := chain.GetHardKeeper()
		require.NoError(t, hard.Deposit(ctx, chain.GetAccountKeeper().GetModuleAddress(types.ModuleName), coins))
	case types.STRATEGY_TYPE_SAVINGS:
		SeedSavingsBacking(t, chain, ctx, coins)
	default:
		t.Fatalf("unexpected strategy %v", vault.Strategies)
	}
}

// SeedSavingsBacking adds Earn's test funds to Savings without issuing shares.
func SeedSavingsBacking(t testing.TB, chain app.TestApp, ctx sdk.Context, coins sdk.Coins) {
	t.Helper()
	sk := chain.GetSavingsKeeper()
	addr := chain.GetAccountKeeper().GetModuleAddress(types.ModuleName)
	require.NoError(t, chain.GetBankKeeper().SendCoinsFromModuleToModule(ctx, types.ModuleName, savings.ModuleName, coins))
	existing, _ := sk.GetDeposit(ctx, addr)
	sk.SetDeposit(ctx, savings.NewDeposit(addr, existing.Amount.Add(coins...)))
}
