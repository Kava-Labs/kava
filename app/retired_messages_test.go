package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	core "github.com/cometbft/cometbft/rpc/core/types"
	cmt "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/x/authz"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	gov "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	legacygov "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	change "github.com/cosmos/cosmos-sdk/x/params/types/proposal"
	"github.com/stretchr/testify/require"

	committee "github.com/kava-labs/kava/x/committee/types"
	incentive "github.com/kava-labs/kava/x/incentive/types"
	swap "github.com/kava-labs/kava/x/swap/types"
)

func TestRetiredIncentiveModule(t *testing.T) {
	app := NewTestApp()
	start := time.Unix(1750000000, 0).UTC()
	app.InitializeFromGenesisStatesWithTime(start)
	ctx := app.NewContext(false, tmproto.Header{Height: 2, Time: start})
	requireRetiredIncentive(t, &app.App, ctx)
	mod := app.mm.Modules[incentive.ModuleName]
	_, begin := mod.(module.BeginBlockAppModule)
	_, end := mod.(module.EndBlockAppModule)
	require.False(t, begin)
	require.False(t, end)
	require.Nil(t, ModuleBasics[incentive.ModuleName].GetTxCmd())
	require.Nil(t, ModuleBasics[incentive.ModuleName].GetQueryCmd())
	for _, method := range []string{"Params", "Rewards", "RewardFactors", "Apy"} {
		require.Nil(t, app.GRPCQueryRouter().Route("/kava.incentive.v1beta1.Query/"+method))
	}
	genesis := mod.(module.HasGenesis)
	cfg := MakeEncodingConfig()
	require.JSONEq(t, "{}", string(genesis.DefaultGenesis(app.appCodec)))
	require.JSONEq(t, "{}", string(genesis.ExportGenesis(ctx, app.appCodec)))
	for _, old := range []string{`{"params":{}}`, `{"earn_claims":[]}`, `{"swap_reward_state":{}}`} {
		require.Error(t, genesis.ValidateGenesis(app.appCodec, cfg.TxConfig, json.RawMessage(old)))
	}
}

func TestRetiredSwapRoutes(t *testing.T) {
	app := NewTestApp()
	mod := app.mm.Modules[swap.ModuleName]
	_, begin := mod.(module.BeginBlockAppModule)
	_, end := mod.(module.EndBlockAppModule)
	require.False(t, begin)
	require.False(t, end)
	require.Nil(t, ModuleBasics[swap.ModuleName].GetTxCmd())
	require.Nil(t, ModuleBasics[swap.ModuleName].GetQueryCmd())
	for _, method := range []string{"Params", "Pools", "Deposits"} {
		require.Nil(t, app.GRPCQueryRouter().Route("/kava.swap.v1beta1.Query/"+method))
	}
}

// Historical requests and results must still unpack, including inside Authz.
// A retired operation must never reach fee deduction or change a signer sequence.
func TestRetiredTransactions(t *testing.T) {
	app := NewTestApp()
	cfg := MakeEncodingConfig()
	ownerKey := secp256k1.GenPrivKeyFromSecret([]byte("retired incentive test"))
	granteeKey := secp256k1.GenPrivKeyFromSecret([]byte("claim grantee"))
	owner := sdk.AccAddress(ownerKey.PubKey().Address())
	grantee := sdk.AccAddress(granteeKey.PubKey().Address())
	funds := sdk.NewCoins(sdk.NewInt64Coin("ukava", 1_000_000))
	start := time.Unix(1750000000, 0).UTC()
	genesis := NewFundedGenStateWithSameCoins(app.appCodec, funds, []sdk.AccAddress{owner, grantee})
	app.InitializeFromGenesisStatesWithTime(start, genesis)
	ctx := app.NewContext(false, tmproto.Header{Height: 2, Time: start, ChainID: TestChainId})
	archive := &retiredTxArchive{result: core.ResultTx{Height: ctx.BlockHeight()}, registry: cfg.InterfaceRegistry}
	app.RegisterTxService(client.Context{}.WithClient(archive).WithTxConfig(cfg.TxConfig))
	queries := tx.NewServiceClient(&baseapp.QueryServiceTestHelper{GRPCQueryRouter: app.GRPCQueryRouter(), Ctx: ctx})
	signed := func(key *secp256k1.PrivKey, msgs ...sdk.Msg) []byte {
		t.Helper()
		signer := sdk.AccAddress(key.PubKey().Address())
		acc := app.accountKeeper.GetAccount(ctx, signer)
		rng := rand.New(rand.NewSource(1)) //nolint:gosec // The SDK uses this to generate a repeatable test memo.
		txn, err := sims.GenSignedMockTx(rng, cfg.TxConfig, msgs,
			sdk.NewCoins(sdk.NewInt64Coin("ukava", 100)), 500_000, TestChainId,
			[]uint64{acc.GetAccountNumber()}, []uint64{acc.GetSequence()}, key)
		require.NoError(t, err)
		raw, err := cfg.TxConfig.TxEncoder()(txn)
		require.NoError(t, err)
		return raw
	}
	reject := func(key *secp256k1.PrivKey, msgs ...sdk.Msg) {
		t.Helper()
		raw := signed(key, msgs...)
		archive.checkQueries(t, queries, raw, msgs)
		// BaseApp sets GasWanted to the signed gas limit only after running ante.
		check := app.CheckTx(abci.RequestCheckTx{Tx: raw})
		require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), check.Code, check.Log)
		require.Zero(t, check.GasWanted)
		deliver := app.DeliverTx(abci.RequestDeliverTx{Tx: raw})
		require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), deliver.Code, deliver.Log)
		require.Zero(t, deliver.GasWanted)
	}

	// v0.28.2 request bytes for this signer, decoded independently of the
	// current constructors. All three mint requests use the same wire fields.
	const sender = "0a2b6b61766131767361767a753530636b39367763646b68673773386466303677636a647a3938763273657a6a"
	var retired []string
	checkRetired := func(moduleName, kind, payload string) {
		t.Helper()
		url := "/kava." + moduleName + ".v1beta1." + kind
		retired = append(retired, url)
		bz, err := hex.DecodeString(sender + payload)
		require.NoError(t, err)
		var msg sdk.Msg
		require.NoError(t, app.appCodec.UnpackAny(&codectypes.Any{TypeUrl: url, Value: bz}, &msg))
		repacked, err := codectypes.NewAnyWithValue(msg)
		require.NoError(t, err)
		require.Equal(t, bz, repacked.Value, url)
		require.Equal(t, []sdk.AccAddress{owner}, msg.GetSigners())
		require.Nil(t, app.MsgServiceRouter().Handler(msg), url)
		require.ErrorIs(t, msg.ValidateBasic(), sdkerrors.ErrNotSupported, url)
		var response tx.MsgResponse
		require.NoError(t, app.appCodec.UnpackAny(&codectypes.Any{TypeUrl: url + "Response"}, &response))
		require.NotNil(t, response)
		amino, err := cfg.Amino.MarshalJSON(msg)
		require.NoError(t, err)
		require.Contains(t, string(amino), moduleName+"/"+kind)
		var decoded sdk.Msg
		require.NoError(t, cfg.Amino.UnmarshalJSON(amino, &decoded))
		require.Equal(t, msg, decoded)

		reject(ownerKey, msg)
		reject(ownerKey, bank.NewMsgSend(owner, grantee, sdk.NewCoins(ukava(1))), msg)
		auth := authz.NewGenericAuthorization(url)
		require.NoError(t, app.authzKeeper.SaveGrant(ctx, grantee, owner, auth, nil))
		exec := authz.NewMsgExec(grantee, []sdk.Msg{msg})
		reject(granteeKey, &exec)
		nested := authz.NewMsgExec(grantee, []sdk.Msg{&exec})
		reject(granteeKey, &nested)
		// Check the separate Authz Amino codec last. It caches JSON on the inner Any.
		require.Contains(t, string(exec.GetSignBytes()), moduleName+"/"+kind)
	}
	// USDX encoded the multiplier directly, the other claims as repeated selections.
	checkRetired("incentive", "MsgClaimUSDXMintingReward", "12056c61726765")
	for _, name := range []string{"Hard", "Delegator", "Swap", "Savings", "Earn"} {
		checkRetired("incentive", "MsgClaim"+name+"Reward", "120e0a05756b61766112056c61726765")
	}
	const mint = "12326b61766176616c6f7065723179706a70" +
		"306d3034707970373368776774633064676b783065397272796465636b6577613432" +
		"1a0a0a05756b617661120131"
	checkRetired("liquid", "MsgMintDerivative", mint)
	checkRetired("router", "MsgMintDeposit", mint)
	checkRetired("router", "MsgDelegateMintDeposit", mint)
	// A single ukava. Earn also specifies the Savings strategy.
	const deposit = "120a0a05756b617661120131"
	checkRetired("earn", "MsgDeposit", deposit+"1802")
	checkRetired("savings", "MsgDeposit", deposit)

	// Include every v1 swap field, including the repeated coin and lock height.
	id := "1240" + strings.Repeat("61", 64)
	checkRetired("bep3", "MsgCreateAtomicSwap", "12"+sender[2:]+
		"1a0472656376220473656e642a"+id[2:]+"3080c49fd5063a080a03626e6212013140dc01")
	checkRetired("bep3", "MsgClaimAtomicSwap", id+"1a"+id[2:])
	checkRetired("bep3", "MsgRefundAtomicSwap", id)

	// Swap deposits and both trades share the same wire fields. Each uses
	// 1 ukava, 2 usdx, 1% slippage and a deadline after the test block.
	const pair = deposit + "1a090a0475736478120132221131303030303030303030303030303030302880a4a7da06"
	checkRetired("swap", "MsgDeposit", pair)
	checkRetired("swap", "MsgSwapExactForTokens", pair)
	checkRetired("swap", "MsgSwapForExactTokens", pair)
	checkRetired("swap", "MsgWithdraw", "1201331a0a0a05756b61766112013122090a04757364781201322880a4a7da06")

	// Every Kava message with no handler needs a case above. This also catches
	// a service allowlist that accidentally drops a live route.
	var unhandled []string
	for _, url := range app.interfaceRegistry.ListImplementations(sdk.MsgInterfaceProtoName) {
		if strings.HasPrefix(url, "/kava.") && app.MsgServiceRouter().HandlerByTypeURL(url) == nil {
			unhandled = append(unhandled, url)
		}
	}
	require.ElementsMatch(t, retired, unhandled)

	// Parameter proposals carry the old keys and JSON values as strings.
	// All three submission formats must still unpack without the subspace.
	content := change.NewParameterChangeProposal("Swap", "Update fee and pools", swapParamChanges())
	legacy, err := legacygov.NewMsgSubmitProposal(content, nil, owner)
	require.NoError(t, err)
	action, err := gov.NewLegacyContent(content, app.govKeeper.GetGovernanceAccount(ctx).GetAddress().String())
	require.NoError(t, err)
	proposal, err := gov.NewMsgSubmitProposal([]sdk.Msg{action}, nil, owner.String(), "", "Swap", "Update fee and pools")
	require.NoError(t, err)
	member, err := committee.NewMsgSubmitProposal(content, owner, 3)
	require.NoError(t, err)
	for _, msg := range []sdk.Msg{legacy, proposal, member} {
		archive.checkQueries(t, queries, signed(ownerKey, msg), []sdk.Msg{msg})
		exec := authz.NewMsgExec(grantee, []sdk.Msg{msg})
		archive.checkQueries(t, queries, signed(granteeKey, &exec), []sdk.Msg{&exec})
	}

	for _, state := range []sdk.Context{ctx, app.NewContext(true, ctx.BlockHeader())} {
		for _, addr := range []sdk.AccAddress{owner, grantee} {
			require.Equal(t, funds, app.bankKeeper.GetAllBalances(state, addr))
			require.Zero(t, app.accountKeeper.GetAccount(state, addr).GetSequence())
		}
	}
	requireRetiredIncentive(t, &app.App, ctx)

	submit := func(msg sdk.Msg) abci.ResponseDeliverTx {
		t.Helper()
		raw := signed(ownerKey, msg)
		check := app.CheckTx(abci.RequestCheckTx{Tx: raw})
		require.Zero(t, check.Code, check.Log)
		return app.DeliverTx(abci.RequestDeliverTx{Tx: raw})
	}
	for _, url := range retired {
		// The owner can still revoke an old grant even though it cannot execute.
		revoke := authz.NewMsgRevoke(owner, grantee, url)
		res := submit(&revoke)
		require.Zero(t, res.Code, res.Log)
		auth, _ := app.authzKeeper.GetAuthorization(ctx, grantee, owner, url)
		require.Nil(t, auth)

		// A generic grant carries only the URL. The SDK checks for a registered
		// handler during delivery, after CheckTx has accepted the transaction.
		grant, err := authz.NewMsgGrant(owner, grantee, authz.NewGenericAuthorization(url), nil)
		require.NoError(t, err)
		res = submit(grant)
		require.Equal(t, sdkerrors.ErrInvalidType.ABCICode(), res.Code, res.Log)
		auth, _ = app.authzKeeper.GetAuthorization(ctx, grantee, owner, url)
		require.Nil(t, auth)
	}

	// Granting an unrelated operation still works with the same signer.
	send := authz.NewGenericAuthorization(sdk.MsgTypeURL(&bank.MsgSend{}))
	grant, err := authz.NewMsgGrant(owner, grantee, send, nil)
	require.NoError(t, err)
	res := submit(grant)
	require.Zero(t, res.Code, res.Log)
	actual, _ := app.authzKeeper.GetAuthorization(ctx, grantee, owner, send.MsgTypeURL())
	require.Equal(t, send, actual)
}

// Supply a one-transaction block from CometBFT. Queries go through the app's
// registered SDK services, including protobuf response decoding on the client.
type retiredTxArchive struct {
	client.TendermintRPC
	result   core.ResultTx
	registry codectypes.InterfaceRegistry
}

func (a *retiredTxArchive) Block(context.Context, *int64) (*core.ResultBlock, error) {
	block := cmt.MakeBlock(a.result.Height, cmt.Txs{a.result.Tx}, &cmt.Commit{}, nil)
	return &core.ResultBlock{Block: block}, nil
}

func (a *retiredTxArchive) Tx(context.Context, []byte, bool) (*core.ResultTx, error) {
	return &a.result, nil
}

func (a *retiredTxArchive) TxSearch(context.Context, string, bool, *int, *int, string) (*core.ResultTxSearch, error) {
	return &core.ResultTxSearch{Txs: []*core.ResultTx{&a.result}, TotalCount: 1}, nil
}

func (a *retiredTxArchive) checkQueries(t *testing.T, queries tx.ServiceClient, raw cmt.Tx, msgs []sdk.Msg) {
	t.Helper()
	a.result.Tx, a.result.Hash = raw, raw.Hash()
	ctx := t.Context()
	decoded, err := queries.TxDecode(ctx, &tx.TxDecodeRequest{TxBytes: raw})
	require.NoError(t, err)
	found, err := queries.GetTx(ctx, &tx.GetTxRequest{Hash: a.result.Hash.String()})
	require.NoError(t, err)
	events := []string{fmt.Sprintf("tx.height=%d", a.result.Height)}
	search, err := queries.GetTxsEvent(ctx, &tx.GetTxsEventRequest{Events: events})
	require.NoError(t, err)
	require.Len(t, search.Txs, 1)
	block, err := queries.GetBlockWithTxs(ctx, &tx.GetBlockWithTxsRequest{Height: a.result.Height})
	require.NoError(t, err)
	require.Equal(t, [][]byte{raw}, block.Block.Data.Txs)
	require.Len(t, block.Txs, 1)
	for _, got := range []*tx.Tx{decoded.Tx, found.Tx, search.Txs[0], block.Txs[0]} {
		require.NotNil(t, got)
		require.NoError(t, got.UnpackInterfaces(a.registry))
		require.Equal(t, msgs, got.GetMsgs())
	}
}
