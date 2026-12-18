package keeper_test

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/kavadist/types"
)

func TestHandleCommunityPoolMultiSpendProposal(t *testing.T) {
	chain := app.NewTestApp().InitializeFromGenesisStates()
	ctx := chain.NewContext(false, tmproto.Header{})
	addr, distrKeeper := chain.GenesisAddrs[0], chain.GetDistrKeeper()
	initBalances := chain.GetBankKeeper().GetAllBalances(ctx, addr)

	// add coins to the module account and fund fee pool
	macc := distrKeeper.GetDistributionAccount(ctx)
	fundAmount := sdk.NewCoins(sdk.NewInt64Coin("ukava", 1000000))
	require.NoError(t, chain.FundModuleAccount(ctx, macc.GetName(), fundAmount))
	feePool := distrKeeper.GetFeePool(ctx)
	feePool.CommunityPool = sdk.NewDecCoinsFromCoins(fundAmount...)
	distrKeeper.SetFeePool(ctx, feePool)

	proposalAmount1 := int64(1100)
	proposalAmount2 := int64(1200)
	proposal := types.NewCommunityPoolMultiSpendProposal("test title", "description", []types.MultiSpendRecipient{
		{
			Address: addr.String(),
			Amount:  sdk.NewCoins(sdk.NewInt64Coin("ukava", proposalAmount1)),
		},
		{
			Address: addr.String(),
			Amount:  sdk.NewCoins(sdk.NewInt64Coin("ukava", proposalAmount2)),
		},
	})
	// Exercise the registered governance type and route used by stored proposals.
	encoded, err := chain.AppCodec().MarshalInterface(proposal)
	require.NoError(t, err)
	var content govv1beta1.Content
	require.NoError(t, chain.AppCodec().UnmarshalInterface(encoded, &content))
	handler := chain.GetGovKeeper().LegacyRouter().GetRoute(content.ProposalRoute())
	require.NoError(t, handler(ctx, content))

	balances := chain.GetBankKeeper().GetAllBalances(ctx, addr)
	expected := initBalances.AmountOf("ukava").Add(sdkmath.NewInt(proposalAmount1 + proposalAmount2))
	require.Equal(t, expected, balances.AmountOf("ukava"))
}
