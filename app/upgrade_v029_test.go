package app

import (
	"fmt"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/libs/log"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	community "github.com/kava-labs/kava/x/community/types"
	incentive "github.com/kava-labs/kava/x/incentive/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
)

// registerRehearsalUpgrade binds a plan only in the test executable. The
// counter distinguishes a successful upgrade from a skipped or repeated one.
func registerRehearsalUpgrade(app *App, name string) *int {
	return registerFundedUpgrade(app, name, liquidRewardFunding{})
}

func registerFundedUpgrade(app *App, name string, funding liquidRewardFunding) *int {
	calls := 0
	handler := func(ctx sdk.Context, _ upgrade.Plan, from module.VersionMap) (module.VersionMap, error) {
		calls++
		return app.runV029Upgrade(ctx, from, funding)
	}
	app.upgradeKeeper.SetUpgradeHandler(name, handler)
	return &calls
}

// Recreate the Community v1 store to exercise consecutive migrations and
// verify that a later failure leaves the original state available for retry.
func TestV029Upgrade(t *testing.T) {
	const height int64 = 3
	home := t.TempDir()
	plan := upgrade.Plan{Name: t.Name(), Height: height}
	start := time.Unix(1750000000, 0).UTC()
	header := func(h int64) tmproto.Header {
		return tmproto.Header{ChainID: TestChainId, Height: h, Time: start.Add(time.Duration(h) * time.Second)}
	}

	SetSDKConfig()
	withApp := func(run func(*App)) {
		t.Helper()
		db, err := dbm.NewGoLevelDB("application", home)
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Close()) }()
		app := NewApp(log.NewNopLogger(), db, home, nil, MakeEncodingConfig(),
			DefaultOptions, baseapp.SetChainID(TestChainId))
		defer func() { require.NoError(t, app.Close()) }()
		require.False(t, app.upgradeKeeper.HasHandler(plan.Name))
		run(app)
	}

	claim := []byte{0x01, 0xfe}
	deadline := []byte("incentive/ClaimEnd")
	var before []byte
	withApp(func(app *App) {
		TestApp{App: *app}.InitializeFromGenesisStatesWithTime(start)
		// The genesis helper committed block 1 and began block 2.
		ctx := app.NewContext(false, header(height-1))
		ctx.KVStore(app.keys[community.StoreKey]).Delete(community.ParamsKey)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		ctx.KVStore(app.keys[incentive.StoreKey]).Set(claim, []byte("legacy claim"))
		ctx.KVStore(app.keys[params.StoreKey]).Set(deadline, []byte(`"2030-01-01T00:00:00Z"`))
		versions[incentive.ModuleName] = 1
		versions[community.ModuleName] = 1
		versions[kavadist.ModuleName] = 1
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
		app.EndBlock(abci.RequestEndBlock{Height: height - 1})
		before = app.Commit().Data
	})

	withApp(func(app *App) {
		// A missing registration must halt the upgrade before it can commit.
		app.configurator = module.NewConfigurator(app.appCodec, app.MsgServiceRouter(), app.GRPCQueryRouter())
		calls := registerRehearsalUpgrade(app, plan.Name)
		defer func() {
			require.Contains(t, fmt.Sprint(recover()), "no migrations found for module community")
			require.Equal(t, 1, *calls)
			require.Equal(t, height-1, app.LastBlockHeight())
		}()
		app.BeginBlock(abci.RequestBeginBlock{Header: header(height)})
	})

	// Simulate a missing account only in the uncommitted block. KavaDist
	// must fail after Community and Incentive migrated. Reopen U-1 below.
	withApp(func(app *App) {
		app.upgradeKeeper.SetUpgradeHandler(plan.Name, func(
			ctx sdk.Context, _ upgrade.Plan, from module.VersionMap,
		) (module.VersionMap, error) {
			acc := app.accountKeeper.GetModuleAccount(ctx, kavadist.KavaDistMacc)
			app.accountKeeper.RemoveAccount(ctx, acc)
			versions, err := app.runV029Upgrade(ctx, from, liquidRewardFunding{})
			require.False(t, ctx.KVStore(app.keys[community.StoreKey]).Has(community.ParamsKey))
			require.True(t, ctx.KVStore(app.keys[incentive.StoreKey]).Has(claim))
			require.True(t, ctx.KVStore(app.keys[params.StoreKey]).Has(deadline))
			return versions, err
		})
		defer func() {
			require.Contains(t, fmt.Sprint(recover()), "missing or invalid kavadist module account")
			require.Equal(t, height-1, app.LastBlockHeight())
		}()
		app.BeginBlock(abci.RequestBeginBlock{Header: header(height)})
	})

	// Retry with the real registrations, then restart once more.
	for _, h := range []int64{height, height + 1} {
		withApp(func(app *App) {
			require.Equal(t, h-1, app.LastBlockHeight())
			wantCalls := 0
			if h == height {
				wantCalls = 1
				require.Equal(t, before, app.LastCommitID().Hash)
				ctx := app.NewContext(true, header(h-1))
				pending, found := app.upgradeKeeper.GetUpgradePlan(ctx)
				require.True(t, found)
				require.Equal(t, plan, pending)
				require.Equal(t, uint64(1), app.upgradeKeeper.GetModuleVersionMap(ctx)[community.ModuleName])
				require.False(t, ctx.KVStore(app.keys[community.StoreKey]).Has(community.ParamsKey))
				require.True(t, ctx.KVStore(app.keys[incentive.StoreKey]).Has(claim))
				require.True(t, ctx.KVStore(app.keys[params.StoreKey]).Has(deadline))
				addr := app.accountKeeper.GetModuleAddress(kavadist.KavaDistMacc)
				require.NotNil(t, app.accountKeeper.GetAccount(ctx, addr))
			}

			calls := registerRehearsalUpgrade(app, plan.Name)
			app.BeginBlock(abci.RequestBeginBlock{Header: header(h)})
			app.EndBlock(abci.RequestEndBlock{Height: h})
			app.Commit()

			ctx := app.NewContext(true, header(h))
			require.Equal(t, wantCalls, *calls)
			require.Equal(t, uint64(3), app.upgradeKeeper.GetModuleVersionMap(ctx)[community.ModuleName])
			require.Equal(t, uint64(2), app.upgradeKeeper.GetModuleVersionMap(ctx)[kavadist.ModuleName])
			requireRetiredIncentive(t, app, ctx)
			params, found := app.communityKeeper.GetParams(ctx)
			require.True(t, found)
			require.Equal(t, community.DefaultParams(), params)
			require.Equal(t, height, app.upgradeKeeper.GetDoneHeight(ctx, plan.Name))
			_, pending := app.upgradeKeeper.GetUpgradePlan(ctx)
			require.False(t, pending)
		})
	}
}
