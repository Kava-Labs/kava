package app

import (
	"encoding/json"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/libs/log"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmt "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/stretchr/testify/require"

	community "github.com/kava-labs/kava/x/community/types"
	incentive "github.com/kava-labs/kava/x/incentive/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
)

func internalTestnetGenesis(t *testing.T) *cmt.GenesisDoc {
	t.Helper()
	SetSDKConfig()
	genesis, err := cmt.GenesisDocFromFile("../ci/env/kava-internal-testnet/genesis.json")
	require.NoError(t, err)
	return genesis
}

func initInternalTestnet(t *testing.T, app *App, genesis *cmt.GenesisDoc) (tmproto.Header, []abci.VoteInfo) {
	t.Helper()
	params := genesis.ConsensusParams.ToProto()
	result := app.InitChain(abci.RequestInitChain{
		ChainId:         genesis.ChainID,
		InitialHeight:   genesis.InitialHeight,
		Time:            genesis.GenesisTime,
		ConsensusParams: &params,
		AppStateBytes:   genesis.AppState,
	})
	vals, err := cmt.PB2TM.ValidatorUpdates(result.Validators)
	require.NoError(t, err)
	require.Len(t, vals, 2)

	header := tmproto.Header{
		ChainID:         genesis.ChainID,
		Height:          genesis.InitialHeight,
		Time:            genesis.GenesisTime,
		ProposerAddress: vals[0].Address,
	}
	app.BeginBlock(abci.RequestBeginBlock{Header: header})
	app.EndBlock(abci.RequestEndBlock{Height: header.Height})
	app.Commit()

	votes := make([]abci.VoteInfo, 0, len(vals))
	for _, val := range vals {
		votes = append(votes, abci.VoteInfo{Validator: cmt.TM2PB.Validator(val), SignedLastBlock: true})
	}
	return header, votes
}

// validate-genesis alone cannot tell us whether the signed validator
// transactions execute or Community actually has coins to pay the next block.
func TestInternalTestnetStaking(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	app := NewApp(log.NewNopLogger(), dbm.NewMemDB(), t.TempDir(), nil,
		MakeEncodingConfig(), DefaultOptions, baseapp.SetChainID(genesis.ChainID))
	defer func() { require.NoError(t, app.Close()) }()

	// Check the fixture itself before the SDK has a chance to skip absent
	// modules or the app fills in an empty KavaDist genesis.
	var state GenesisState
	require.NoError(t, json.Unmarshal(genesis.AppState, &state))
	require.JSONEq(t, "{}", string(state[kavadist.ModuleName]))
	require.JSONEq(t, "{}", string(state[incentive.ModuleName]))
	var pool community.GenesisState
	require.NoError(t, app.appCodec.UnmarshalJSON(state[community.ModuleName], &pool))
	require.Equal(t, "317097.919837645865043125", pool.Params.StakingRewardsPerSecond.String())
	require.Equal(t, community.DefaultStakingRewardsState(), pool.StakingRewardsState)

	require.JSONEq(t, `{"deposits":[]}`, string(state["savings"]))
	header, votes := initInternalTestnet(t, app, genesis)
	// Both reserves come from the same 100 million KAVA testnet allocation.
	ctx := app.NewContext(true, header)
	signing := app.evmKeeper.GetParams(ctx)
	for _, url := range retiredSigningURLs() {
		require.Nil(t, signing.EIP712AllowedMsgFromMsgType(url))
		require.NotContains(t, string(state["authz"]), url)
	}
	for _, url := range []string{
		"/kava.committee.v1beta1.MsgVote",
		"/kava.liquid.v1beta1.MsgBurnDerivative",
		"/kava.router.v1beta1.MsgWithdrawBurn",
		"/kava.router.v1beta1.MsgWithdrawBurnUndelegate",
		"/kava.earn.v1beta1.MsgWithdraw",
	} {
		require.NotNil(t, signing.EIP712AllowedMsgFromMsgType(url), url)
	}
	require.Contains(t, string(state["authz"]), "/kava.liquid.v1beta1.MsgBurnDerivative")
	unbond := burnUndelegateSigning()
	require.Equal(t, &unbond, signing.EIP712AllowedMsgFromMsgType("/kava.liquid.v1beta1.MsgBurnUndelegate"))
	require.NotContains(t, string(state["authz"]), unbond.MsgTypeUrl)

	reserve := func(module string) int64 {
		address := app.accountKeeper.GetModuleAddress(module)
		return app.bankKeeper.GetBalance(ctx, address, "ukava").Amount.Int64()
	}
	require.Equal(t, int64(46_464_804_375_656), reserve(community.ModuleAccountName))
	require.Equal(t, int64(53_535_195_624_344), reserve(kavadist.KavaDistMacc))

	checkPayout := func(blockTime time.Time, amount string) {
		t.Helper()
		header.Height++
		header.Time = blockTime
		check := expectRewardBlock(t, app, app.NewContext(true, header), nil)
		events := app.BeginBlock(abci.RequestBeginBlock{
			Header: header, LastCommitInfo: abci.CommitInfo{Votes: votes},
		}).Events
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		check(app.NewContext(true, header), events)
		paid, _ := rewardEvents(t, app, events)
		require.Equal(t, []string{amount}, paid)
	}
	// CometBFT uses genesis time at height 1, then validator time. Simulate
	// a reset 30 days after the reserve was sampled at mainnet 23,992,215.
	// A stale genesis date would drain the pool in the first interval.
	reset := time.Date(2027, 1, 16, 19, 20, 9, 137351599, time.UTC)
	checkPayout(reset, "821917808219ukava")
	checkPayout(reset.Add(6*time.Second), "1902587ukava")
}
