package keeper_test

import (
	"testing"
	"time"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/cdp/keeper"
	"github.com/kava-labs/kava/x/cdp/types"
)

type cdpHooks struct {
	created, modified []types.CDP
}

func (h *cdpHooks) AfterCDPCreated(_ sdk.Context, cdp types.CDP) {
	h.created = append(h.created, cdp)
}

func (h *cdpHooks) BeforeCDPModified(_ sdk.Context, cdp types.CDP) {
	h.modified = append(h.modified, cdp)
}

func TestOptionalCDPHooks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hooks *cdpHooks
	}{
		{"unregistered", nil},
		{"registered", &cdpHooks{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain := app.NewTestApp()
			cdc := chain.AppCodec()
			start := time.Unix(1700000000, 0).UTC()
			owner := sdk.AccAddress("test cdp owner addr!")
			chain.InitializeFromGenesisStatesWithTime(start,
				app.NewFundedGenStateWithSameCoins(cdc, cs(c("xrp", 300_000_000)), []sdk.AccAddress{owner}),
				NewPricefeedGenStateMulti(cdc), NewCDPGenStateMulti(cdc),
			)
			ctx := chain.NewContext(false, tmproto.Header{Time: start, Height: 2})
			// Use the app's initialized stores with a keeper that has no preinstalled hooks.
			subspace, ok := chain.GetParamsKeeper().GetSubspace(types.ModuleName)
			require.True(t, ok)
			prices := chain.GetPriceFeedKeeper()
			auctions := chain.GetAuctionKeeper()
			k := keeper.NewKeeper(cdc, chain.GetKVStoreKey(types.StoreKey), subspace, prices,
				auctions, chain.GetBankKeeper(), chain.GetAccountKeeper(), app.GetMaccPerms())
			if tc.hooks != nil {
				k.SetHooks(tc.hooks)
			}

			const collateralType = "xrp-a"
			position := func() types.CDP {
				t.Helper()
				cdp, found := k.GetCdpByOwnerAndCollateralType(ctx, owner, collateralType)
				require.True(t, found)
				return cdp
			}
			require.NoError(t, k.AddCdp(ctx, owner, c("xrp", 200_000_000), c("usdx", 15_000_000), collateralType))
			created := position()
			require.NoError(t, k.DepositCollateral(ctx, owner, owner, c("xrp", 10_000_000), collateralType))
			deposited := position()
			require.NoError(t, k.WithdrawCollateral(ctx, owner, owner, c("xrp", 5_000_000), collateralType))
			withdrawn := position()
			require.NoError(t, k.AddPrincipal(ctx, owner, collateralType, c("usdx", 2_000_000)))
			drawn := position()
			require.NoError(t, k.RepayPrincipal(ctx, owner, collateralType, c("usdx", 1_000_000)))
			repaid := position()
			require.Equal(t, c("xrp", 205_000_000), repaid.Collateral)
			require.Equal(t, c("usdx", 16_000_000), repaid.Principal)

			cp, ok := k.GetCollateral(ctx, collateralType)
			require.True(t, ok)
			k.SetPreviousAccrualTime(ctx, collateralType, start)
			ctx = ctx.WithBlockTime(start.Add(time.Hour))
			require.NoError(t, k.AccumulateInterest(ctx, collateralType))
			require.NoError(t, k.SynchronizeInterestForRiskyCDPs(ctx, d("100"), cp))
			accrued := position()
			require.True(t, accrued.AccumulatedFees.IsPositive())

			// Exercise both liquidation paths from the same position.
			_, err := prices.SetPrice(ctx, sdk.AccAddress{}, cp.LiquidationMarketID, d("0.10"), ctx.BlockTime().Add(time.Hour))
			require.NoError(t, err)
			require.NoError(t, prices.SetCurrentPrices(ctx, cp.LiquidationMarketID))
			manual, _ := ctx.CacheContext()
			automatic, _ := ctx.CacheContext()
			require.NoError(t, k.AttemptKeeperLiquidation(manual, owner, owner, collateralType))
			require.NoError(t, k.LiquidateCdps(automatic, cp.LiquidationMarketID, collateralType, cp.LiquidationRatio, i(1)))
			for _, result := range []sdk.Context{manual, automatic} {
				_, found := k.GetCdpByOwnerAndCollateralType(result, owner, collateralType)
				require.False(t, found)
				require.Empty(t, k.GetDeposits(result, created.ID))
				require.Len(t, auctions.GetAllAuctions(result), 1)
			}

			if tc.hooks != nil {
				require.Equal(t, []types.CDP{created}, tc.hooks.created)
				require.Equal(t, []types.CDP{created, deposited, withdrawn, drawn, repaid, accrued, accrued}, tc.hooks.modified)
			}
		})
	}
}
