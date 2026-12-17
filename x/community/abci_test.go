package community_test

import (
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/community"
	"github.com/kava-labs/kava/x/community/keeper"
	"github.com/kava-labs/kava/x/community/types"
)

func TestStakingRewardsAcrossMigration(t *testing.T) {
	app.SetSDKConfig()
	tApp := app.NewTestApp()
	tApp.InitializeFromGenesisStates()
	k := tApp.GetCommunityKeeper()
	ak := tApp.GetAccountKeeper()
	bk := tApp.GetBankKeeper()

	// A legacy switch due at the upgrade block must never replace the live rate.
	now := time.Unix(1800000000, 0).UTC()
	ctx := tApp.NewContext(true, tmproto.Header{Height: 3, Time: now})
	rate := sdkmath.LegacyMustNewDecFromStr("2.5")
	params := types.NewParams(now, rate, sdkmath.LegacyNewDec(1000))
	store := ctx.KVStore(tApp.GetKVStoreKey(types.StoreKey))
	store.Set(types.ParamsKey, tApp.AppCodec().MustMarshal(&params))
	state := types.NewStakingRewardsState(now.Add(-1500*time.Millisecond), sdkmath.LegacyMustNewDecFromStr("0.75"))
	k.SetStakingRewardsState(ctx, state)
	require.NoError(t, tApp.FundModuleAccount(ctx, types.ModuleName, sdk.NewCoins(sdk.NewInt64Coin("ukava", 100))))

	collector := ak.GetModuleAddress(authtypes.FeeCollectorName)
	before := bk.GetBalance(ctx, collector, "ukava")
	mint := tApp.GetMintKeeper().GetParams(ctx)
	distribution := tApp.GetDistrKeeper().GetParams(ctx)
	require.NoError(t, keeper.NewMigrator(k).Migrate2to3(ctx))
	require.Equal(t, state, k.GetStakingRewardsState(ctx))
	require.Equal(t, before, bk.GetBalance(ctx, collector, "ukava"))

	// 1.5 seconds * 2.5 ukava/second + 0.75 carried = 4.5. The next second
	// consumes the remaining 0.5, for a total of 7 ukava.
	for i, tc := range []struct {
		total int64
		carry string
	}{
		{4, "0.5"},
		{7, "0"},
	} {
		blockTime := now.Add(time.Duration(i) * time.Second)
		ctx = ctx.WithBlockTime(blockTime).WithBlockHeight(3 + int64(i))
		community.BeginBlocker(ctx, k)

		require.Equal(t, before.AddAmount(sdkmath.NewInt(tc.total)), bk.GetBalance(ctx, collector, "ukava"))
		require.Equal(t, sdk.NewCoins(sdk.NewInt64Coin("ukava", 100-tc.total)), k.GetModuleAccountBalance(ctx))
		wantState := types.NewStakingRewardsState(blockTime, sdkmath.LegacyMustNewDecFromStr(tc.carry))
		require.Equal(t, wantState, k.GetStakingRewardsState(ctx))
		require.Equal(t, mint, tApp.GetMintKeeper().GetParams(ctx))
		require.Equal(t, distribution, tApp.GetDistrKeeper().GetParams(ctx))
	}
}
