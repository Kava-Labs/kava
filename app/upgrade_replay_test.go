//go:build upgrade_replay && rocksdb

// This file is also compiled in a disposable copy of the previous release.
// Keep calls to candidate-only code in upgrade_replay_candidate_test.go.
package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Kava-Labs/opendb"
	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/libs/log"
	"github.com/cometbft/cometbft/libs/tempfile"
	core "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/state"
	cmt "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/store"
	pruning "github.com/cosmos/cosmos-sdk/store/pruning/types"
	"github.com/cosmos/cosmos-sdk/version"
	"github.com/cosmos/cosmos-sdk/x/upgrade"
	upgradetypes "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

const (
	replayChainID  = "kava_2222-10"
	replayPlanName = "kava-upgrade-rehearsal"
	replayState    = "replay-state.json"
)

// H is the restored height. The recorded H+1 block commits the app hash at H.
// Each further block supplies a signed commit and deterministic ABCI inputs.
type replayInputs struct {
	Chain   string `json:"chain"`
	Height  int64  `json:"height"`
	AppHash string `json:"app_hash"`
	BlockID string `json:"block_id"`
	blocks  [5]core.ResultBlock
	sets    [4]cmt.ValidatorSet
}

func readReplay(t *testing.T) *replayInputs {
	t.Helper()
	if runtime.GOOS == "linux" {
		t.Cleanup(func() {
			var usage syscall.Rusage
			require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &usage))
			fmt.Printf("peak rss KiB %d\n", usage.Maxrss)
		})
	}
	dir := os.Getenv("WD_INPUTS")
	require.NotEmpty(t, dir)
	inputs := os.DirFS(dir)
	read := func(name string) []byte {
		t.Helper()
		data, err := fs.ReadFile(inputs, name)
		require.NoError(t, err)
		return data
	}

	var r replayInputs
	require.NoError(t, json.Unmarshal(read("manifest.json"), &r))
	require.Equal(t, replayChainID, r.Chain)
	require.Positive(t, r.Height)
	for i := range r.blocks {
		result := &r.blocks[i]
		require.NoError(t, cmtjson.Unmarshal(read(fmt.Sprintf("block-%d.json", i)), result))
		b := result.Block
		require.NotNil(t, b)
		require.Equal(t, r.Chain, b.ChainID)
		require.Equal(t, r.Height+int64(i), b.Height)
		require.NoError(t, b.ValidateBasic())
		id := replayBlockID(t, b)
		require.True(t, result.BlockID.Equals(id), "wrong block ID at %d", b.Height)
		if i == 0 {
			require.Equal(t, strings.ToLower(r.BlockID), hex.EncodeToString(id.Hash))
		} else {
			prev := &r.blocks[i-1]
			require.True(t, prev.BlockID.Equals(b.LastBlockID))
			require.True(t, b.Time.After(prev.Block.Time))
			median, err := state.MedianTime(b.LastCommit, &r.sets[i-1])
			require.NoError(t, err)
			require.True(t, b.Time.Equal(median))
			require.Equal(t, prev.Block.NextValidatorsHash, b.ValidatorsHash)
			require.NoError(t, r.sets[i-1].VerifyCommit(r.Chain, prev.BlockID, b.Height-1, b.LastCommit))
		}
		if i < len(r.sets) {
			r.sets[i] = replayValidators(t, b, read(fmt.Sprintf("validators-%d.json", i)))
		}
	}
	h1 := r.blocks[1].Block
	require.Len(t, h1.AppHash, sha256.Size)
	require.Equal(t, strings.ToLower(r.AppHash), hex.EncodeToString(h1.AppHash))
	fmt.Printf("verified blocks %d..%d, commits %d..%d, H+1 txs=%d evidence=%d validators=%d\n",
		r.Height, r.Height+4, r.Height, r.Height+3, len(h1.Txs), len(h1.Evidence.Evidence), r.sets[0].Size())
	return &r
}

func replayValidators(t *testing.T, b *cmt.Block, data []byte) cmt.ValidatorSet {
	t.Helper()
	var rpc core.ResultValidators
	require.NoError(t, cmtjson.Unmarshal(data, &rpc))
	require.Equal(t, b.Height, rpc.BlockHeight)
	require.Positive(t, rpc.Total)
	require.Equal(t, rpc.Total, rpc.Count)
	require.Len(t, rpc.Validators, rpc.Total)
	// Commit signatures are positional. Preserve Comet's RPC order.
	set := cmt.ValidatorSet{Validators: rpc.Validators}
	for _, v := range set.Validators {
		require.NoError(t, v.ValidateBasic())
		require.Positive(t, v.VotingPower)
	}
	require.True(t, set.HasAddress(b.ProposerAddress))
	require.Equal(t, []byte(b.ValidatorsHash), set.Hash())
	return set
}

func replayBlockID(t *testing.T, b *cmt.Block) cmt.BlockID {
	t.Helper()
	parts, err := b.MakePartSet(cmt.BlockPartSizeBytes)
	require.NoError(t, err)
	return cmt.BlockID{Hash: b.Hash(), PartSetHeader: parts.Header()}
}

// Match CometBFT's buildLastCommitInfo and execBlockOnProxyApp.
func replayRequest(b *cmt.Block, previous *cmt.ValidatorSet) abci.RequestBeginBlock {
	sigs := b.LastCommit.Signatures
	votes := make([]abci.VoteInfo, len(sigs))
	for j, val := range previous.Validators {
		votes[j] = abci.VoteInfo{
			Validator:       cmt.TM2PB.Validator(val),
			SignedLastBlock: sigs[j].BlockIDFlag != cmt.BlockIDFlagAbsent,
		}
	}
	return abci.RequestBeginBlock{
		Hash: b.Hash(), Header: *b.Header.ToProto(), ByzantineValidators: b.Evidence.Evidence.ToABCI(),
		LastCommitInfo: abci.CommitInfo{Round: b.LastCommit.Round, Votes: votes},
	}
}

// After H+1, only the recorded proposer and votes (including their times)
// are inputs. Rebuild empty blocks with the local parent and state roots.
// The signatures authenticate the original blocks only. This is an ABCI
// simulation, with no validator signing or consensus on the synthetic fork.
func (r *replayInputs) nextBlock(t *testing.T, i int, s state.State) *cmt.Block {
	t.Helper()
	recorded := r.blocks[i].Block
	require.Equal(t, s.LastBlockHeight+1, recorded.Height)
	require.Equal(t, r.sets[i-1].Hash(), s.LastValidators.Hash(), "cannot replay votes after validator change")
	require.True(t, s.Validators.HasAddress(recorded.ProposerAddress), "recorded proposer no longer active")
	votes := recorded.LastCommit
	commit := cmt.NewCommit(votes.Height, votes.Round, s.LastBlockID, votes.Signatures)
	b, err := s.MakeBlock(recorded.Height, nil, commit, nil, recorded.ProposerAddress)
	require.NoError(t, err)
	require.NoError(t, b.ValidateBasic())
	require.True(t, b.Time.Equal(recorded.Time))
	return b
}

func openReplayApp(t *testing.T, home string, beforeLoad func(*App)) *App {
	t.Helper()
	require.NotEmpty(t, home)
	data := filepath.Join(home, "data")
	// Opening RocksDB can write metadata. Only work on disposable copies.
	path, err := filepath.EvalSymlinks(filepath.Join(data, "application.db", "CURRENT"))
	require.NoError(t, err)
	absolute, err := filepath.Abs(path)
	require.NoError(t, err)
	require.NotContains(t, absolute, "/checkpoints/")
	require.NoFileExists(t, filepath.Join(filepath.Dir(home), "manifest.json"))
	require.NoFileExists(t, filepath.Join(home, "config", "priv_validator_key.json"))
	require.NoFileExists(t, filepath.Join(home, "config", "node_key.json"))
	opts := viper.New()
	opts.SetConfigFile(filepath.Join(home, "config", "app.toml"))
	require.NoError(t, opts.ReadInConfig())
	require.Equal(t, "rocksdb", opts.GetString("app-db-backend"))
	SetSDKConfig()
	db, err := opendb.OpenDB(opts, data, "application", dbm.RocksDBBackend)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	options := DefaultOptions
	options.SkipLoadLatest = beforeLoad != nil
	app := NewApp(log.NewNopLogger(), db, home, nil, MakeEncodingConfig(), options,
		baseapp.SetChainID(replayChainID), baseapp.SetIAVLDisableFastNode(true),
		baseapp.SetIAVLCacheSize(100000), baseapp.SetInterBlockCache(store.NewCommitKVStoreCacheManager()),
		baseapp.SetPruning(pruning.NewCustomPruningOptions(128, 10)))
	require.False(t, app.upgradeKeeper.HasHandler(replayPlanName))
	if beforeLoad != nil {
		beforeLoad(app)
		require.NoError(t, app.LoadLatestVersion())
	}
	return app
}

func replayInfo(t *testing.T, app *App) abci.ResponseInfo {
	t.Helper()
	info := app.Info(abci.RequestInfo{})
	id := app.LastCommitID()
	require.Equal(t, id.Version, info.LastBlockHeight)
	require.Equal(t, id.Hash, info.LastBlockAppHash)
	require.Len(t, info.LastBlockAppHash, sha256.Size)
	return info
}

// Keep the fields used by Comet's State.MakeBlock across binary restarts.
// An EndBlock validator change takes effect two heights later.
func commitReplayBlock(t *testing.T, app *App, home string, b *cmt.Block, s *state.State) {
	t.Helper()
	end := app.EndBlock(abci.RequestEndBlock{Height: b.Height})
	raw, err := json.Marshal(end.Events)
	require.NoError(t, err)
	eventBytes := (&abci.ResponseEndBlock{Events: end.Events}).Size()
	fmt.Printf("end_events height=%d count=%d bytes=%d hash=%x\n",
		b.Height, len(end.Events), eventBytes, sha256.Sum256(raw))
	encoded, err := end.Marshal()
	require.NoError(t, err)
	fmt.Printf("end_response height=%d bytes=%d sha256=%x\n", b.Height, len(encoded), sha256.Sum256(encoded))
	updates, err := cmt.PB2TM.ValidatorUpdates(end.ValidatorUpdates)
	require.NoError(t, err)
	s.LastValidators, s.Validators = s.Validators, s.NextValidators
	s.NextValidators = s.Validators.Copy()
	require.NoError(t, s.NextValidators.UpdateWithChangeSet(updates))
	s.ConsensusParams = s.ConsensusParams.Update(end.ConsensusParamUpdates)
	require.NoError(t, s.ConsensusParams.ValidateBasic())
	s.Version.Consensus.App = s.ConsensusParams.Version.App
	s.LastBlockID, s.LastBlockHeight = replayBlockID(t, b), b.Height
	start := time.Now()
	s.AppHash = app.Commit().Data
	fmt.Printf("commit_time height=%d duration_us=%d\n", b.Height, time.Since(start).Microseconds())
	info := replayInfo(t, app)
	require.Equal(t, b.Height, info.LastBlockHeight)
	require.Equal(t, s.AppHash, info.LastBlockAppHash)
	data, err := cmtjson.Marshal(s)
	require.NoError(t, err)
	require.NoError(t, tempfile.WriteFileAtomic(filepath.Join(home, replayState), data, 0o600))
	fmt.Printf("commit %d %X\n", b.Height, s.AppHash)
}

// TestUpgradeReplay runs the old application's control or scheduling phase.
// The two runs start from separate copies of the same checkpoint.
func TestUpgradeReplay(t *testing.T) {
	home, phase := os.Getenv("WD_HOME"), os.Getenv("WD_PHASE")
	require.Contains(t, []string{"inputs", "control", "schedule"}, phase)
	fmt.Printf("phase=%s revision=%s go=%s\n", phase, version.Commit, runtime.Version())
	r := readReplay(t)
	if phase == "inputs" {
		return
	}
	app := openReplayApp(t, home, nil)
	previous := replayInfo(t, app)
	require.Equal(t, r.Height, previous.LastBlockHeight)
	require.Equal(t, []byte(r.blocks[1].Block.AppHash), previous.LastBlockAppHash)
	fmt.Printf("restored %d %X\n", r.Height, previous.LastBlockAppHash)

	block := r.blocks[1].Block
	req := replayRequest(block, &r.sets[0])
	app.BeginBlock(req)
	txs := r.blocks[1].Block.Txs
	results := make([]*abci.ResponseDeliverTx, len(txs))
	for i, tx := range txs {
		res := app.DeliverTx(abci.RequestDeliverTx{Tx: tx})
		results[i] = &res
	}
	next := r.blocks[2].Block
	s := state.State{
		ChainID: r.Chain, Validators: &r.sets[1], NextValidators: &r.sets[2],
		LastResultsHash: cmt.NewResults(results).Hash(), ConsensusParams: *cmt.DefaultConsensusParams(),
	}
	s.Version.Consensus = block.Version
	// A partial EndBlock update may omit Version. ConsensusHash alone
	// authenticates only the block size and gas limits.
	s.ConsensusParams.Version.App = block.Version.App
	require.Equal(t, []byte(next.LastResultsHash), s.LastResultsHash)
	plan := upgradetypes.Plan{Name: replayPlanName, Height: next.Height}
	if phase == "schedule" {
		ctx := app.NewContext(false, req.Header)
		_, exists := app.upgradeKeeper.GetUpgradePlan(ctx)
		require.False(t, exists, "refusing to overwrite an existing plan")
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
	}
	commitReplayBlock(t, app, home, block, &s)
	require.Equal(t, next.Version, s.Version.Consensus)
	require.Equal(t, []byte(next.NextValidatorsHash), s.NextValidators.Hash())
	require.Equal(t, []byte(next.ConsensusHash), s.ConsensusParams.Hash())
	if phase == "control" {
		require.Equal(t, []byte(next.AppHash), s.AppHash)
		fmt.Printf("control matched app and tx result roots at %d\n", req.Header.Height)
		return
	}
	before := replayInfo(t, app)
	require.NotEqual(t, []byte(next.AppHash), before.LastBlockAppHash)
	begin := replayRequest(r.nextBlock(t, 2, s), s.LastValidators)
	require.PanicsWithValue(t, upgrade.BuildUpgradeNeededMsg(plan), func() { app.BeginBlock(begin) })
	saved, err := app.upgradeKeeper.ReadUpgradeInfoFromDisk()
	require.NoError(t, err)
	require.Equal(t, plan.Name, saved.Name)
	require.Equal(t, plan.Height, saved.Height)
	require.Equal(t, before, replayInfo(t, app))
	fmt.Printf("expected upgrade stop at %d, last commit %d\n", plan.Height, before.LastBlockHeight)
}
