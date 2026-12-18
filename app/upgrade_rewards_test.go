package app

import (
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	mint "github.com/cosmos/cosmos-sdk/x/mint/types"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	proposal "github.com/cosmos/cosmos-sdk/x/params/types/proposal"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	committee "github.com/kava-labs/kava/x/committee/types"
	community "github.com/kava-labs/kava/x/community/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
)

// Run the unchanged payout on a discarded copy of the prior commit with the
// next block's exact timestamp. Distribution consumes the fee collector later
// in BeginBlock, so check the transfer itself as well as the committed state.
func expectRewardBlock(t *testing.T, app *App, before sdk.Context) func(sdk.Context, []abci.Event) {
	t.Helper()
	address := app.accountKeeper.GetModuleAddress
	collector := address(authtypes.FeeCollectorName)
	pool := address(community.ModuleAccountName)
	dist := address(kavadist.KavaDistMacc)
	fund := address(kavadist.FundModuleAccount)
	denom := app.stakingKeeper.BondDenom(before)
	bk := app.bankKeeper
	ck := app.communityKeeper

	ref, _ := before.CacheContext()
	ck.PayoutAccumulatedStakingRewards(ref)
	payout := bk.GetBalance(ref, collector, denom).Sub(bk.GetBalance(before, collector, denom))
	wantPool := bk.GetAllBalances(ref, pool)
	wantState := ck.GetStakingRewardsState(ref)
	wantParams, ok := ck.GetParams(before)
	require.True(t, ok)
	wantSupply := bk.GetSupply(before, denom)
	wantDist, wantFund := bk.GetAllBalances(before, dist), bk.GetAllBalances(before, fund)
	wantMint, wantTax := app.mintKeeper.GetParams(before), app.distrKeeper.GetCommunityTax(before)

	return func(ctx sdk.Context, events []abci.Event) {
		t.Helper()
		actual, found := ck.GetParams(ctx)
		require.True(t, found)
		require.Equal(t, wantParams, actual)
		params := ctx.KVStore(app.keys[community.StoreKey]).Get(community.ParamsKey)
		require.Equal(t, app.appCodec.MustMarshal(&wantParams), params)
		state := ck.GetStakingRewardsState(ctx)
		require.Equal(t, wantState, state)
		require.Equal(t, wantPool, bk.GetAllBalances(ctx, pool))
		require.Equal(t, wantDist, bk.GetAllBalances(ctx, dist))
		require.Equal(t, wantFund, bk.GetAllBalances(ctx, fund))
		require.Equal(t, wantSupply, bk.GetSupply(ctx, denom))
		require.Equal(t, wantTax, app.distrKeeper.GetCommunityTax(ctx))
		require.Equal(t, wantMint, app.mintKeeper.GetParams(ctx))
		requireRetiredKavaDist(t, app, ctx)

		paid, transferred := rewardEvents(t, app, events)
		var expected []string
		if !payout.IsZero() {
			expected = []string{payout.String()}
		}
		require.Equal(t, expected, paid)
		require.Equal(t, expected, transferred)
		fmt.Printf("reward height=%d paid=%v transfer=%v rate=%s time=%s carry=%s supply=%s kavadist=%s "+
			"kava-fund=%s community=%s\n", ctx.BlockHeight(), paid, transferred, actual.StakingRewardsPerSecond,
			state.LastAccumulationTime.Format(time.RFC3339Nano), state.LastTruncationError, wantSupply,
			wantDist, wantFund, wantPool)
	}
}

func rewardEvents(t *testing.T, app *App, events []abci.Event) (paid, transferred []string) {
	t.Helper()
	address := app.accountKeeper.GetModuleAddress
	collector := address(authtypes.FeeCollectorName).String()
	pool := address(community.ModuleAccountName).String()
	dist := address(kavadist.KavaDistMacc).String()
	for _, e := range events {
		attr := func(key string) string {
			a, _ := sdk.Event(e).GetAttribute(key)
			return a.Value
		}
		switch e.Type {
		case kavadist.ModuleName, "inflation_stop":
			t.Fatalf("unexpected retired event %s", e.Type)
		case community.EventTypeStakingRewardsPaid:
			paid = append(paid, attr(community.AttributeKeyStakingRewardAmount))
		case bank.EventTypeTransfer:
			require.NotEqual(t, dist, attr(bank.AttributeKeySender))
			if attr(bank.AttributeKeySender) == pool && attr(bank.AttributeKeyRecipient) == collector {
				transferred = append(transferred, attr(sdk.AttributeKeyAmount))
			}
		}
	}
	return paid, transferred
}

func requireRetiredKavaDist(t *testing.T, app *App, ctx sdk.Context) {
	t.Helper()
	addr := app.accountKeeper.GetModuleAddress(kavadist.KavaDistMacc)
	acc := app.accountKeeper.GetAccount(ctx, addr).(authtypes.ModuleAccountI)
	require.False(t, acc.HasPermission(authtypes.Minter))
	_, found := app.paramsKeeper.GetSubspace(kavadist.ModuleName)
	require.False(t, found)
	for _, com := range app.committeeKeeper.GetCommittees(ctx) {
		for _, permission := range com.GetPermissions() {
			if p, ok := permission.(*committee.ParamsChangePermission); ok {
				for _, change := range p.AllowedParamsChanges {
					require.NotEqual(t, kavadist.ModuleName, change.Subspace)
				}
			}
		}
	}
	for _, store := range []struct {
		name   string
		prefix []byte
	}{
		{kavadist.StoreKey, nil},
		{params.StoreKey, []byte(kavadist.ModuleName + "/")},
	} {
		iter := sdk.KVStorePrefixIterator(ctx.KVStore(app.keys[store.name]), store.prefix)
		hasKeys := iter.Valid()
		require.NoError(t, iter.Close())
		require.False(t, hasKeys, "stale KavaDist keys in %s", store.name)
	}
}

func TestV029RewardRetirement(t *testing.T) {
	start := time.Unix(1750000000, 0).UTC()
	testApp := NewTestApp()
	app := &testApp.App
	m := mint.DefaultGenesisState()
	m.Minter.Inflation = sdk.ZeroDec()
	m.Params.InflationMin, m.Params.InflationMax = sdk.ZeroDec(), sdk.ZeroDec()
	testApp.InitializeFromGenesisStatesWithTime(start, GenesisState{mint.ModuleName: app.appCodec.MustMarshalJSON(m)})
	header := tmproto.Header{ChainID: TestChainId, Height: 2, Time: start}
	ctx := app.NewContext(false, header)
	plan := upgrade.Plan{Name: t.Name(), Height: header.Height + 1}

	// Seed the old stores directly. A due switch would reset the rate, zero
	// the tax and sweep non-KAVA funds if the old blocker still ran.
	// v0.28.2 NewParams(start, 2.5, 100), including the retired tags 1 and 3.
	legacy, err := hex.DecodeString(legacyCommunityParamsHex)
	require.NoError(t, err)
	ctx.KVStore(app.keys[community.StoreKey]).Set(community.ParamsKey, legacy)
	app.communityKeeper.SetStakingRewardsState(ctx, community.NewStakingRewardsState(start, sdk.MustNewDecFromStr("0.75")))
	funds := sdk.NewCoins(sdk.NewInt64Coin("ukava", 100))
	require.NoError(t, testApp.FundModuleAccount(ctx, community.ModuleAccountName, funds))
	require.NoError(t, testApp.FundModuleAccount(ctx, kavadist.KavaDistMacc, sdk.NewCoins(sdk.NewInt64Coin("hard", 45))))
	acc := app.accountKeeper.GetModuleAccount(ctx, kavadist.KavaDistMacc).(*authtypes.ModuleAccount)
	acc.Permissions = []string{authtypes.Minter}
	app.accountKeeper.SetModuleAccount(ctx, acc)
	ctx.KVStore(app.keys[params.StoreKey]).Set([]byte("kavadist/Active"), []byte("true"))
	ctx.KVStore(app.keys[kavadist.StoreKey]).Set([]byte{1, 1}, sdk.FormatTimeBytes(start))
	versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
	versions[community.ModuleName], versions[kavadist.ModuleName], versions[committee.ModuleName] = 2, 1, 1
	app.upgradeKeeper.SetModuleVersionMap(ctx, versions)

	// A passing v1 proposal is waiting for the very next BeginBlock.
	voter := sdk.AccAddress("a committee member!!")
	const key = "Active"
	grant := &committee.ParamsChangePermission{AllowedParamsChanges: committee.AllowedParamsChanges{
		{Subspace: kavadist.ModuleName, Key: key},
		{Subspace: "auction", Key: key},
		{Subspace: kavadist.ModuleName, Key: "Periods"},
	}}
	retired := &committee.ParamsChangePermission{AllowedParamsChanges: grant.AllowedParamsChanges[:1]}
	com := committee.MustNewMemberCommittee(1, "test", []sdk.AccAddress{voter},
		[]committee.Permission{retired, grant, &committee.TextPermission{}}, sdk.OneDec(), time.Hour,
		committee.TALLY_OPTION_FIRST_PAST_THE_POST)
	app.committeeKeeper.SetCommittee(ctx, com)
	change := proposal.NewParameterChangeProposal("Activate", "Old parameter change", []proposal.ParamChange{
		proposal.NewParamChange(kavadist.ModuleName, key, "true"),
	})
	app.committeeKeeper.SetProposal(ctx, committee.MustNewProposal(change, 1, com.ID, start.Add(time.Hour)))
	app.committeeKeeper.SetVote(ctx, committee.NewVote(1, voter, committee.VOTE_TYPE_YES))
	require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
	app.EndBlock(abci.RequestEndBlock{Height: header.Height})
	app.Commit()

	calls := registerRehearsalUpgrade(app, plan.Name)
	header.Height++
	header.Time = start.Add(time.Second)
	check := expectRewardBlock(t, app, app.NewContext(true, header))
	events := app.BeginBlock(abci.RequestBeginBlock{Header: header}).Events
	app.EndBlock(abci.RequestEndBlock{Height: header.Height})
	app.Commit()
	ctx = app.NewContext(true, header)
	require.Equal(t, 1, *calls)
	check(ctx, events)
	require.Equal(t, app.mm.GetVersionMap(), app.upgradeKeeper.GetModuleVersionMap(ctx))
	require.Equal(t, "97ukava", app.communityKeeper.GetModuleAccountBalance(ctx).String())
	require.Equal(t, "0.250000000000000000", app.communityKeeper.GetStakingRewardsState(ctx).LastTruncationError.String())
	got, ok := app.committeeKeeper.GetCommittee(ctx, com.ID)
	require.True(t, ok)
	require.Equal(t, []committee.Permission{
		&committee.ParamsChangePermission{AllowedParamsChanges: grant.AllowedParamsChanges[1:2]},
		&committee.TextPermission{},
	}, got.GetPermissions())
	_, pending := app.committeeKeeper.GetProposal(ctx, 1)
	require.False(t, pending)
	var outcomes []string
	for _, e := range events {
		if e.Type == committee.EventTypeProposalClose {
			outcome, _ := sdk.Event(e).GetAttribute(committee.AttributeKeyProposalOutcome)
			outcomes = append(outcomes, outcome.Value)
		}
	}
	require.Equal(t, []string{committee.Invalid.String()}, outcomes)
	handleChange := app.govKeeper.LegacyRouter().GetRoute(change.ProposalRoute())
	require.ErrorIs(t, handleChange(ctx, change), proposal.ErrUnknownSubspace)
	require.Error(t, app.committeeKeeper.ValidatePubProposal(ctx, change))
}
