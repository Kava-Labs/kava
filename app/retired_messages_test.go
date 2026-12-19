package app

import (
	"encoding/hex"
	"encoding/json"
	"math/rand"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/x/authz"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	incentive "github.com/kava-labs/kava/x/incentive/types"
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
		decoded, err := cfg.TxConfig.TxDecoder()(raw)
		require.NoError(t, err)
		require.Len(t, decoded.GetMsgs(), len(msgs))
		check := app.CheckTx(abci.RequestCheckTx{Tx: raw})
		require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), check.Code, check.Log)
		deliver := app.DeliverTx(abci.RequestDeliverTx{Tx: raw})
		require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), deliver.Code, deliver.Log)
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
		require.Equal(t, []sdk.AccAddress{owner}, msg.GetSigners())
		require.Nil(t, app.MsgServiceRouter().Handler(msg))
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
	for _, addr := range []sdk.AccAddress{owner, grantee} {
		require.Equal(t, funds, app.bankKeeper.GetAllBalances(ctx, addr))
		require.Zero(t, app.accountKeeper.GetAccount(ctx, addr).GetSequence())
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
