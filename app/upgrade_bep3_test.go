package app

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/module"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"

	bep3 "github.com/kava-labs/kava/x/bep3/types"
	committee "github.com/kava-labs/kava/x/committee/types"
	issuance "github.com/kava-labs/kava/x/issuance/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
)

func requireBEP3Retired(t *testing.T, app *App, ctx sdk.Context) {
	t.Helper()
	requireRetiredSubspace(t, app, ctx, bep3.ModuleName)
	requireNoKeys(t, app, ctx, bep3.StoreKey, nil)
	addr, perms := app.accountKeeper.GetModuleAddressAndPermissions(bep3.ModuleName)
	require.Equal(t, auth.NewModuleAddress(bep3.ModuleName), addr)
	require.Empty(t, perms)
	acc := app.accountKeeper.GetAccount(ctx, addr).(*auth.ModuleAccount)
	require.NoError(t, acc.Validate())
	require.Empty(t, acc.Permissions)
	require.True(t, app.bankKeeper.BlockedAddr(addr))
}

func TestRetiredBEP3Module(t *testing.T) {
	chain := NewTestApp().InitializeFromGenesisStates()
	ctx := chain.NewContext(false, tmproto.Header{Height: 2, ChainID: TestChainId})
	requireBEP3Retired(t, &chain.App, ctx)
	mod := chain.mm.Modules[bep3.ModuleName]
	_, begin := mod.(module.BeginBlockAppModule)
	_, end := mod.(module.EndBlockAppModule)
	require.False(t, begin)
	require.False(t, end)
	require.Nil(t, ModuleBasics[bep3.ModuleName].GetTxCmd())
	require.Nil(t, ModuleBasics[bep3.ModuleName].GetQueryCmd())
	for _, method := range []string{"Params", "AssetSupply", "AssetSupplies", "AtomicSwap", "AtomicSwaps"} {
		require.Nil(t, chain.GRPCQueryRouter().Route("/kava.bep3.v1beta1.Query/"+method))
	}
	require.Nil(t, proto.MessageType("kava.bep3.v1beta1.AtomicSwap"))
	require.Nil(t, proto.EnumValueMap("kava.bep3.v1beta1.SwapStatus"))
	genesis := mod.(module.HasGenesis)
	cfg := MakeEncodingConfig()
	require.JSONEq(t, "{}", string(genesis.DefaultGenesis(chain.appCodec)))
	require.JSONEq(t, "{}", string(genesis.ExportGenesis(ctx, chain.appCodec)))
	for _, old := range []string{`{"params":{}}`, `{"supplies":[]}`, `{"atomic_swaps":[]}`, `{"previous_block_time":""}`} {
		require.Error(t, genesis.ValidateGenesis(chain.appCodec, cfg.TxConfig, json.RawMessage(old)))
	}

	from := sdk.AccAddress("synthetic swap owner")
	to := auth.NewModuleAddress(bep3.ModuleName)
	funds := sdk.NewCoins(ukava(5))
	require.NoError(t, chain.FundAccount(ctx, from, funds))
	for _, msg := range []sdk.Msg{
		bank.NewMsgSend(from, to, funds),
		&bank.MsgMultiSend{
			Inputs: []bank.Input{bank.NewInput(from, funds)}, Outputs: []bank.Output{bank.NewOutput(to, funds)},
		},
	} {
		_, err := chain.MsgServiceRouter().Handler(msg)(ctx, msg)
		require.ErrorIs(t, err, sdkerrors.ErrUnauthorized)
	}
	require.Equal(t, funds, chain.bankKeeper.GetAllBalances(ctx, from))
	require.Empty(t, chain.bankKeeper.GetAllBalances(ctx, to))
}

func TestBEP3GenesisRejectsOldPermissions(t *testing.T) {
	for _, perm := range []string{auth.Minter, auth.Burner} {
		for _, omit := range []bool{false, true} {
			chain := NewTestApp()
			gs := NewDefaultGenesisState()
			maps.Copy(gs, NewAuthBankGenesisBuilder().WithSimpleModuleAccount(bep3.ModuleName, sdk.NewCoins(), perm).
				BuildMarshalled(chain.AppCodec()))
			if omit {
				delete(gs, bep3.ModuleName)
			}
			data, err := json.Marshal(GenesisStateWithSingleValidator(&chain, gs))
			require.NoError(t, err)
			require.PanicsWithError(t, "bep3: invalid module permission "+perm, func() {
				chain.InitChain(abci.RequestInitChain{
					Time: time.Unix(1700000000, 0).UTC(), ChainId: TestChainId, InitialHeight: 1,
					ConsensusParams: sims.DefaultConsensusParams, AppStateBytes: data,
				})
			})
		}
	}
}

func TestV029BEP3Retirement(t *testing.T) {
	chain := NewTestApp().InitializeFromGenesisStates()
	ctx := chain.NewContext(false, tmproto.Header{Height: 2, ChainID: TestChainId})
	app := &chain.App
	store := ctx.KVStore(app.keys[bep3.StoreKey])
	paramStore := ctx.KVStore(app.keys[params.StoreKey])
	clock, err := time.Unix(100, 0).UTC().MarshalBinary()
	require.NoError(t, err)
	store.Set([]byte{4, 4}, clock)
	paramKey := []byte("bep3/AssetParams")
	paramStore.Set(paramKey, []byte("[]"))
	funds := sdk.NewCoins(ukava(11), sdk.NewInt64Coin("bnb", 7))
	require.NoError(t, chain.FundModuleAccount(ctx, bep3.ModuleName, funds))
	acc := app.accountKeeper.GetModuleAccount(ctx, bep3.ModuleName).(*auth.ModuleAccount)
	acc.Permissions = []string{auth.Burner, auth.Minter}
	acc.Sequence = 12
	app.accountKeeper.SetModuleAccount(ctx, acc)
	versions := app.mm.GetVersionMap()
	versions[bep3.ModuleName], versions[committee.ModuleName] = 1, 4
	missing := maps.Clone(versions)
	delete(missing, bep3.ModuleName)
	_, err = app.runV029Upgrade(ctx, missing, liquidRewardFunding{})
	require.ErrorContains(t, err, "unexpected BEP3 consensus version 0")
	missing[bep3.ModuleName] = 3
	_, err = app.runV029Upgrade(ctx, missing, liquidRewardFunding{})
	require.ErrorContains(t, err, "unexpected BEP3 consensus version 3")
	_, err = app.runV029Upgrade(ctx, app.mm.GetVersionMap(), liquidRewardFunding{})
	require.ErrorContains(t, err, "still has permissions")

	// Failure in a later module must roll back even a successful BEP3 removal.
	invalid, _ := ctx.CacheContext()
	app.accountKeeper.RemoveAccount(invalid, app.accountKeeper.GetModuleAccount(invalid, kavadist.KavaDistMacc))
	later := maps.Clone(versions)
	later[kavadist.ModuleName] = 1
	_, err = app.runV029Upgrade(invalid, later, liquidRewardFunding{})
	require.ErrorContains(t, err, "missing or invalid kavadist module account")
	require.Equal(t, acc, app.accountKeeper.GetAccount(invalid, acc.GetAddress()))
	require.Equal(t, clock, invalid.KVStore(app.keys[bep3.StoreKey]).Get([]byte{4, 4}))
	require.True(t, invalid.KVStore(app.keys[params.StoreKey]).Has(paramKey))

	store.Set([]byte{1, 1}, []byte("orphan"))
	_, err = app.runV029Upgrade(ctx, versions, liquidRewardFunding{})
	require.ErrorContains(t, err, "expiry index")
	require.Equal(t, acc, app.accountKeeper.GetAccount(ctx, acc.GetAddress()))
	require.Equal(t, clock, store.Get([]byte{4, 4}))
	require.True(t, paramStore.Has(paramKey))
	store.Delete([]byte{1, 1})

	// A nonzero balance alone must not block retirement or authorize a transfer.
	events := len(ctx.EventManager().Events())
	updated, err := app.runV029Upgrade(ctx, versions, liquidRewardFunding{})
	require.NoError(t, err)
	require.Equal(t, uint64(2), updated[bep3.ModuleName])
	require.Equal(t, uint64(5), updated[committee.ModuleName])
	require.Equal(t, app.mm.GetVersionMap(), updated)
	again, err := app.runV029Upgrade(ctx, updated, liquidRewardFunding{})
	require.NoError(t, err)
	require.Equal(t, updated, again)
	require.Len(t, ctx.EventManager().Events(), events)
	requireBEP3Retired(t, app, ctx)
	acc.Permissions = nil
	require.Equal(t, acc, app.accountKeeper.GetAccount(ctx, acc.GetAddress()))
	require.Equal(t, funds, app.bankKeeper.GetAllBalances(ctx, acc.GetAddress()))

	// Stale keys must not be overlooked even if the permissions are clean.
	for _, key := range []string{bep3.StoreKey, params.StoreKey} {
		stale, _ := ctx.CacheContext()
		stale.KVStore(app.keys[key]).Set(paramKey, []byte("[]"))
		_, err = app.runV029Upgrade(stale, updated, liquidRewardFunding{})
		require.ErrorContains(t, err, "still has state")
	}

	require.NotNil(t, app.GRPCQueryRouter().Route("/kava.issuance.v1beta1.Query/Params"))
	for _, msg := range []sdk.Msg{
		&issuance.MsgIssueTokens{}, &issuance.MsgRedeemTokens{}, &issuance.MsgBlockAddress{},
		&issuance.MsgUnblockAddress{}, &issuance.MsgSetPauseStatus{},
	} {
		require.NotNil(t, app.MsgServiceRouter().Handler(msg), sdk.MsgTypeURL(msg))
	}
}
