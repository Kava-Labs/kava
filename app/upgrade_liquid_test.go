package app

import (
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	router "github.com/kava-labs/kava/x/router/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

// Legacy grants survive while Savings and Earn positions move to wallets.
// Check both permitted wallet exits through Authz after restarting.
func TestV029LiquidUpgrade(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	var header tmproto.Header
	var votes []abci.VoteInfo
	var f bkavaFixture
	initial := bkavaPosition{wallet: 6, savings: 4, earn: 10}
	var entries []sdk.Msg
	commit := func(app *App) {
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
	}

	withApp(func(app *App) {
		header, votes = initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f = seedBKAVA(t, app, ctx, config.TxConfig)
		f.check(t, app, ctx, initial)
		mint := liquid.NewMsgMintDerivative(f.alice.addr, f.alice.validator, ukava(1))
		save := savings.NewMsgDeposit(f.alice.addr, sdk.NewCoins(f.coin(1)))
		entries = []sdk.Msg{&mint, &save, earn.NewMsgDeposit(f.alice.addr.String(), f.coin(1), earn.STRATEGY_TYPE_SAVINGS)}
		for _, entry := range entries {
			grant := authz.NewGenericAuthorization(sdk.MsgTypeURL(entry))
			require.NoError(t, app.authzKeeper.SaveGrant(ctx, f.bob, f.alice.addr, grant, nil))
		}
		acc := app.accountKeeper.GetModuleAccount(ctx, liquid.ModuleAccountName).(*authtypes.ModuleAccount)
		acc.Permissions = []string{authtypes.Minter, authtypes.Burner}
		app.accountKeeper.SetModuleAccount(ctx, acc)
		start := app.distrKeeper.GetDelegatorStartingInfo(ctx, f.alice.validator, acc.GetAddress())
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[liquid.ModuleName], versions[router.ModuleName], versions[savings.ModuleName] = 1, 1, 1
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, upgrade.Plan{Name: t.Name(), Height: header.Height + 1}))
		commit(app)

		calls := registerRehearsalUpgrade(app, t.Name())
		ctx = nextProtocolBlock(t, app, &header, votes)
		require.Equal(t, 1, *calls)
		acc.Permissions = []string{authtypes.Burner}
		require.Equal(t, acc, app.accountKeeper.GetAccount(ctx, acc.GetAddress()))
		require.Equal(t, start, app.distrKeeper.GetDelegatorStartingInfo(ctx, f.alice.validator, acc.GetAddress()))
		f.checkReturned(t, app, ctx)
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
		alice := f.alice
		bob := protocolUser{
			key: secp256k1.GenPrivKeyFromSecret([]byte("Bob")), addr: f.bob,
			txConfig: config.TxConfig, fee: alice.fee,
		}
		// Even a funded holder with an old grant cannot top up a position.
		for _, entry := range entries {
			url := sdk.MsgTypeURL(entry)
			grant, _ := app.authzKeeper.GetAuthorization(ctx, f.bob, alice.addr, url)
			require.Equal(t, authz.NewGenericAuthorization(url), grant)
			exec := authz.NewMsgExec(f.bob, []sdk.Msg{entry})
			require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), alice.tryDeliver(t, app, ctx, entry).Code)
			require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), bob.tryDeliver(t, app, ctx, &exec).Code)
		}
		f.checkReturned(t, app, ctx)

		burn := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(3))
		unbond := liquid.NewMsgBurnUndelegate(alice.addr, alice.validator, f.coin(3))
		grantAndExit(t, app, ctx, alice, bob, &burn, &unbond)
		commit(app)
		ctx = app.NewContext(true, header)
		require.Equal(t, f.coin(14), app.bankKeeper.GetBalance(ctx, alice.addr, f.denom))
		f.checkVotingPower(t, app, ctx, 17)
		checkRepairInvariants(t, app, ctx)
	})
}

// Existing positions on a fresh chain still support all five old exit grants.
func TestExistingBKAVAExitGrants(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f := seedBKAVA(t, app, ctx, config.TxConfig)
		alice := f.alice
		bob := protocolUser{
			key: secp256k1.GenPrivKeyFromSecret([]byte("Bob")), addr: f.bob,
			txConfig: config.TxConfig, fee: alice.fee,
		}
		burn := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(1))
		withdraw := savings.NewMsgWithdraw(alice.addr, sdk.NewCoins(f.coin(1)))
		grantAndExit(t, app, ctx, alice, bob, &burn, &withdraw,
			earn.NewMsgWithdraw(alice.addr.String(), f.coin(1), earn.STRATEGY_TYPE_SAVINGS),
			router.NewMsgWithdrawBurn(alice.addr, alice.validator, ukava(2_000_000)),
			router.NewMsgWithdrawBurnUndelegate(alice.addr, alice.validator, ukava(3_000_000)))
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		after := bkavaPosition{wallet: 7, savings: 3, earn: 4, delegated: 3, unbonding: 3}
		f.check(t, app, app.NewContext(true, header), after)
	})
}

func grantAndExit(t *testing.T, app *App, ctx sdk.Context, alice, bob protocolUser, msgs ...sdk.Msg) {
	t.Helper()
	for _, msg := range msgs {
		grant, err := authz.NewMsgGrant(alice.addr, bob.addr, authz.NewGenericAuthorization(sdk.MsgTypeURL(msg)), nil)
		require.NoError(t, err)
		alice.deliver(t, app, ctx, grant)
		exec := authz.NewMsgExec(bob.addr, []sdk.Msg{msg})
		bob.deliver(t, app, ctx, &exec)
	}
}
