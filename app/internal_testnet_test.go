package app

import (
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/libs/log"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmt "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/stretchr/testify/require"
)

// validate-genesis alone cannot tell us whether the signed validator
// transactions execute or Community actually has coins to pay the next block.
func TestInternalTestnetStaking(t *testing.T) {
	SetSDKConfig()
	genesis, err := cmt.GenesisDocFromFile("../ci/env/kava-internal-testnet/genesis.json")
	require.NoError(t, err)
	app := NewApp(log.NewNopLogger(), dbm.NewMemDB(), t.TempDir(), nil,
		MakeEncodingConfig(), DefaultOptions, baseapp.SetChainID(genesis.ChainID))
	defer func() { require.NoError(t, app.Close()) }()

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

	header.Height++
	header.Time = header.Time.Add(6 * time.Second)
	before := app.NewContext(true, header)
	check := expectRewardBlock(t, app, before)
	votes := make([]abci.VoteInfo, 0, len(vals))
	for _, val := range vals {
		votes = append(votes, abci.VoteInfo{Validator: cmt.TM2PB.Validator(val), SignedLastBlock: true})
	}
	events := app.BeginBlock(abci.RequestBeginBlock{
		Header: header, LastCommitInfo: abci.CommitInfo{Votes: votes},
	}).Events
	app.EndBlock(abci.RequestEndBlock{Height: header.Height})
	app.Commit()
	check(app.NewContext(true, header), events)
	// Six seconds at the configured mainnet rate, rounded down to whole ukava.
	paid, _ := rewardEvents(t, app, events)
	require.Equal(t, []string{"1902587ukava"}, paid)
}
