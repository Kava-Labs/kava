package app

import (
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	liquid "github.com/kava-labs/kava/x/liquid/types"
	router "github.com/kava-labs/kava/x/router/types"
)

// Start with live positions and a legacy mint grant. After the migration and
// a restart, use new grants for each of the three remaining exit routes.
func TestV029LiquidUpgrade(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	var header tmproto.Header
	var votes []abci.VoteInfo
	var f bkavaFixture
	initial := bkavaPosition{wallet: 6, savings: 4, earn: 10}
	mint := authz.NewGenericAuthorization(sdk.MsgTypeURL(&liquid.MsgMintDerivative{}))
	commit := func(app *App) {
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
	}

	withApp(func(app *App) {
		header, votes = initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f = seedBKAVA(t, app, ctx, config.TxConfig)
		f.check(t, app, ctx, initial)
		require.NoError(t, app.authzKeeper.SaveGrant(ctx, f.bob, f.alice.addr, mint, nil))
		acc := app.accountKeeper.GetModuleAccount(ctx, liquid.ModuleAccountName).(*authtypes.ModuleAccount)
		acc.Permissions = []string{authtypes.Minter, authtypes.Burner}
		app.accountKeeper.SetModuleAccount(ctx, acc)
		start := app.distrKeeper.GetDelegatorStartingInfo(ctx, f.alice.validator, acc.GetAddress())
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[liquid.ModuleName], versions[router.ModuleName] = 1, 1
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, upgrade.Plan{Name: t.Name(), Height: header.Height + 1}))
		commit(app)

		calls := registerRehearsalUpgrade(app, t.Name())
		ctx = nextProtocolBlock(t, app, &header, votes)
		require.Equal(t, 1, *calls)
		acc.Permissions = []string{authtypes.Burner}
		require.Equal(t, acc, app.accountKeeper.GetAccount(ctx, acc.GetAddress()))
		require.Equal(t, start, app.distrKeeper.GetDelegatorStartingInfo(ctx, f.alice.validator, acc.GetAddress()))
		f.check(t, app, ctx, initial)
		commit(app)
	})

	withApp(func(app *App) {
		calls := registerRehearsalUpgrade(app, t.Name())
		ctx := nextProtocolBlock(t, app, &header, votes)
		require.Zero(t, *calls)
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		require.Equal(t, uint64(2), versions[liquid.ModuleName])
		require.Equal(t, uint64(2), versions[router.ModuleName])
		require.NoError(t, app.liquidKeeper.ValidateModuleAccount(ctx))
		grant, _ := app.authzKeeper.GetAuthorization(ctx, f.bob, f.alice.addr, mint.MsgTypeURL())
		require.Equal(t, mint, grant)
		f.check(t, app, ctx, initial)

		alice := f.alice
		bob := protocolUser{
			key: secp256k1.GenPrivKeyFromSecret([]byte("Bob")), addr: f.bob,
			txConfig: config.TxConfig, fee: alice.fee,
		}
		burn := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(1))
		for _, msg := range []sdk.Msg{
			&burn,
			router.NewMsgWithdrawBurn(alice.addr, alice.validator, ukava(2_000_000)),
			router.NewMsgWithdrawBurnUndelegate(alice.addr, alice.validator, ukava(3_000_000)),
		} {
			grant, err := authz.NewMsgGrant(alice.addr, f.bob, authz.NewGenericAuthorization(sdk.MsgTypeURL(msg)), nil)
			require.NoError(t, err)
			alice.deliver(t, app, ctx, grant)
			exec := authz.NewMsgExec(f.bob, []sdk.Msg{msg})
			bob.deliver(t, app, ctx, &exec)
		}
		commit(app)
		after := bkavaPosition{wallet: 5, savings: 4, earn: 5, delegated: 3, unbonding: 3}
		f.check(t, app, app.NewContext(true, header), after)
	})
}
