package committee_test

import (
	"fmt"
	"testing"
	"time"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/module"
	gov "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	paramtypes "github.com/cosmos/cosmos-sdk/x/params/types"
	"github.com/cosmos/cosmos-sdk/x/params/types/proposal"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/kava-labs/kava/app"
	bep3 "github.com/kava-labs/kava/x/bep3/types"
	"github.com/kava-labs/kava/x/committee"
	"github.com/kava-labs/kava/x/committee/types"
	earn "github.com/kava-labs/kava/x/earn/types"
	incentive "github.com/kava-labs/kava/x/incentive/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	savings "github.com/kava-labs/kava/x/savings/types"
	swap "github.com/kava-labs/kava/x/swap/types"
)

func TestRetiredParamsPermissions(t *testing.T) {
	t.Run("bep3", func(t *testing.T) { testRetiredParamsPermissions(t, bep3.ModuleName, "AssetParams") })
	t.Run("kavadist", func(t *testing.T) { testRetiredParamsPermissions(t, kavadist.ModuleName, "Active") })
	t.Run("incentive", func(t *testing.T) { testRetiredParamsPermissions(t, incentive.ModuleName, "ClaimEnd") })
	t.Run("savings", func(t *testing.T) { testRetiredParamsPermissions(t, savings.ModuleName, "SupportedDenoms") })
	t.Run("swap fee", func(t *testing.T) { testRetiredParamsPermissions(t, swap.ModuleName, "SwapFee") })
	t.Run("swap pools", func(t *testing.T) { testRetiredParamsPermissions(t, swap.ModuleName, "AllowedPools") })
}

func testRetiredParamsPermissions(t *testing.T, subspace, key string) {
	a := app.NewTestApp()
	ctx := a.NewContext(true, tmproto.Header{})
	keeper := a.GetCommitteeKeeper()
	retired := types.AllowedParamsChange{Subspace: subspace, Key: key}
	other := types.AllowedParamsChange{Subspace: "hard", Key: "Markets", SingleSubparamAllowedAttrs: []string{"active"}}
	com := types.MustNewMemberCommittee(7, "test", []sdk.AccAddress{sdk.AccAddress("a committee member!!")},
		[]types.Permission{
			&types.TextPermission{},
			&types.ParamsChangePermission{AllowedParamsChanges: types.AllowedParamsChanges{
				other, retired,
			}},
			&types.SoftwareUpgradePermission{},
		}, sdk.OneDec(), time.Hour, types.TALLY_OPTION_DEADLINE)
	// Old proposals can still decode, but cannot restore a retired grant.
	change := types.MustNewCommitteeChangeProposal("Restore", "Restore the old committee", com)
	require.ErrorIs(t, change.ValidateBasic(), types.ErrInvalidCommittee)
	gs := types.NewGenesisState(1, []types.Committee{com}, nil, nil)
	wantErr := subspace + " parameters are retired"
	require.ErrorContains(t, gs.Validate(), wantErr)
	require.ErrorContains(t, committee.AppModuleBasic{}.ValidateGenesis(
		a.AppCodec(), nil, a.AppCodec().MustMarshalJSON(gs)), wantErr)
	require.Panics(t, func() { committee.InitGenesis(ctx, keeper, gs) })
	require.Empty(t, keeper.GetCommittees(ctx))

	want := []types.Permission{
		&types.TextPermission{},
		&types.ParamsChangePermission{AllowedParamsChanges: types.AllowedParamsChanges{other}},
		&types.SoftwareUpgradePermission{},
	}
	com.SetPermissions(want)
	clean := types.NewGenesisState(1, []types.Committee{com}, nil, nil)
	committee.InitGenesis(ctx, keeper, clean)
	require.Equal(t, want, committee.ExportGenesis(ctx, keeper).GetCommittees()[0].GetPermissions())

	// Reload the proposal to exercise the stored Any.
	var queued types.CommitteeChangeProposal
	a.AppCodec().MustUnmarshal(a.AppCodec().MustMarshal(&change), &queued)
	handler := committee.NewProposalHandler(keeper)
	require.ErrorIs(t, handler(ctx, &queued), types.ErrInvalidPubProposal)
	got, found := keeper.GetCommittee(ctx, com.ID)
	require.True(t, found)
	require.Equal(t, want, got.GetPermissions())
}

func TestCommitteeParamMigrations(t *testing.T) {
	for from := uint64(1); from < committee.ConsensusVersion; from++ {
		t.Run(fmt.Sprintf("from v%d", from), func(t *testing.T) { testCommitteeParamMigrations(t, from) })
	}
}

func testCommitteeParamMigrations(t *testing.T, from uint64) {
	a := app.NewTestApp()
	ctx := a.NewContext(true, tmproto.Header{Time: testTime})
	k := a.GetCommitteeKeeper()
	member := sdk.AccAddress("a committee member!!")
	retired := types.AllowedParamsChange{Subspace: savings.ModuleName, Key: "SupportedDenoms"}
	value := `["ukava"]`
	if from == 4 {
		retired = types.AllowedParamsChange{Subspace: bep3.ModuleName, Key: "AssetParams"}
		value = `[]`
	} else if from >= 5 {
		retired = types.AllowedParamsChange{Subspace: swap.ModuleName, Key: "SwapFee"}
		value = `"0.012300000000000000"`
	}
	keepEarn := types.AllowedParamsChange{Subspace: earn.ModuleName, Key: "AllowedVaults"}
	// An independent parameter with a similar subspace name must still work.
	live := types.AllowedParamsChange{Subspace: retired.Subspace + "2", Key: "Enabled"}
	space := a.GetParamsKeeper().Subspace(live.Subspace).WithKeyTable(paramtypes.NewKeyTable(
		paramtypes.NewParamSetPair([]byte(live.Key), false, func(any) error { return nil }),
	))
	other := types.AllowedParamsChange{Subspace: "hard", Key: "Markets", SingleSubparamAllowedAttrs: []string{"active"}}
	rules := types.AllowedParamsChanges{
		retired, other, retired, live, keepEarn, {Subspace: retired.Subspace, Key: "Unknown"},
		{Subspace: swap.ModuleName, Key: "AllowedPools"},
	}
	if from < 4 {
		rules = append(rules, types.AllowedParamsChange{Subspace: bep3.ModuleName, Key: "AssetParams"})
	}
	if from < 3 {
		rules = append(rules, types.AllowedParamsChange{Subspace: incentive.ModuleName, Key: "ClaimEnd"})
	}
	if from == 1 {
		rules = append(rules, types.AllowedParamsChange{Subspace: kavadist.ModuleName, Key: "Active"})
	}
	onlyRetired := &types.ParamsChangePermission{AllowedParamsChanges: types.AllowedParamsChanges{retired}}
	com := types.MustNewMemberCommittee(1, "member", []sdk.AccAddress{member}, []types.Permission{
		&types.TextPermission{}, onlyRetired, &types.ParamsChangePermission{AllowedParamsChanges: rules},
		&types.SoftwareUpgradePermission{},
	}, sdk.OneDec(), time.Hour, types.TALLY_OPTION_FIRST_PAST_THE_POST)
	k.SetCommittee(ctx, com)
	k.SetCommittee(ctx, types.MustNewMemberCommittee(2, "member with retired permissions", []sdk.AccAddress{member},
		[]types.Permission{onlyRetired}, sdk.OneDec(), time.Hour, types.TALLY_OPTION_DEADLINE))

	// A passing proposal was already queued when the upgrade started.
	enable := proposal.NewParamChange(live.Subspace, live.Key, "true")
	mixed := proposal.NewParameterChangeProposal("Update", "Update both subspaces", []proposal.ParamChange{
		enable, proposal.NewParamChange(retired.Subspace, retired.Key, value),
	})
	k.SetNextProposalID(ctx, 2)
	k.SetProposal(ctx, types.MustNewProposal(mixed, 1, com.ID, testTime.Add(time.Hour)))
	k.SetVote(ctx, types.NewVote(1, member, types.VOTE_TYPE_YES))

	assertCommitteeMigrations(t, a, ctx, from, []types.Permission{
		&types.TextPermission{},
		&types.ParamsChangePermission{AllowedParamsChanges: types.AllowedParamsChanges{other, live, keepEarn}},
		&types.SoftwareUpgradePermission{},
	})

	// The mixed change fails as a whole, even though it updates the live parameter first.
	k.ProcessProposals(ctx)
	require.Empty(t, k.GetProposals(ctx))
	require.Empty(t, k.GetVotes(ctx))
	require.False(t, space.Has(ctx, []byte(live.Key)))
	events := ctx.EventManager().Events()
	require.Len(t, events, 1)
	require.Equal(t, types.EventTypeProposalClose, events[0].Type)
	outcome, found := events[0].GetAttribute(types.AttributeKeyProposalOutcome)
	require.True(t, found)
	require.Equal(t, types.Invalid.String(), outcome.Value)
	_, err := k.SubmitProposal(ctx, member, com.ID, mixed)
	require.ErrorIs(t, err, sdkerrors.ErrUnauthorized)

	allowed := proposal.NewParameterChangeProposal("Update", "Update the live subspace", []proposal.ParamChange{enable})
	id, err := k.SubmitProposal(ctx, member, com.ID, allowed)
	require.NoError(t, err)
	require.Equal(t, uint64(2), id)
	require.NoError(t, k.AddVote(ctx, id, member, types.VOTE_TYPE_YES))
	k.ProcessProposals(ctx)
	require.Equal(t, "true", string(space.GetRaw(ctx, []byte(live.Key))))
}

func assertCommitteeMigrations(t *testing.T, a app.TestApp, ctx sdk.Context, from uint64, want []types.Permission) {
	t.Helper()
	k := a.GetCommitteeKeeper()
	before := committee.ExportGenesis(ctx, k)
	runCommitteeMigrations(t, a, ctx, from)

	gs := committee.ExportGenesis(ctx, k)
	require.NoError(t, gs.Validate())
	committees := gs.GetCommittees()
	require.Len(t, committees, 2)
	require.Equal(t, want, committees[0].GetPermissions())
	require.Empty(t, committees[1].GetPermissions())
	require.Equal(t, before.NextProposalID, gs.NextProposalID)
	require.Equal(t, before.Proposals, gs.Proposals)
	require.Equal(t, before.Votes, gs.Votes)
}

func runCommitteeMigrations(t *testing.T, a app.TestApp, ctx sdk.Context, from uint64) {
	t.Helper()
	k := a.GetCommitteeKeeper()
	manager := module.NewManager(committee.NewAppModule(k, a.GetBankKeeper()))
	cfg := module.NewConfigurator(a.AppCodec(), grpc.NewServer(), grpc.NewServer())
	manager.RegisterServices(cfg)
	versions, err := manager.RunMigrations(ctx, cfg, module.VersionMap{types.ModuleName: from})
	require.NoError(t, err)
	require.Equal(t, module.VersionMap{types.ModuleName: 7}, versions)
}

const hardDenom = "hard"

func TestRetireTokenCommittees(t *testing.T) {
	for from := uint64(1); from <= 5; from++ {
		t.Run(fmt.Sprintf("v%d", from), func(t *testing.T) {
			a := app.NewTestApp().InitializeFromGenesisStates()
			ctx := a.NewContext(false, tmproto.Header{Height: 2, Time: testTime})
			k := a.GetCommitteeKeeper()
			bank := a.GetBankKeeper()
			_, voters := app.GeneratePrivKeyAddressPairs(4)
			coins := []sdk.Coins{
				sdk.NewCoins(sdk.NewInt64Coin(hardDenom, 7), sdk.NewInt64Coin("swp", 2)),
				sdk.NewCoins(sdk.NewInt64Coin(hardDenom, 3)),
				sdk.NewCoins(sdk.NewInt64Coin(hardDenom, 1)),
				sdk.NewCoins(sdk.NewInt64Coin(hardDenom, 5)),
			}
			for i, voter := range voters {
				require.NoError(t, a.FundAccount(ctx, voter, coins[i]))
			}
			// A member committee can have a token committee's old mainnet ID.
			member := types.MustNewMemberCommittee(3, "keep", voters[:1], []types.Permission{&types.TextPermission{}},
				sdk.OneDec(), time.Hour, types.TALLY_OPTION_DEADLINE)
			k.SetCommittee(ctx, member)
			text := gov.NewTextProposal("Title", "Test proposal")
			k.SetNextProposalID(ctx, 51)
			k.SetProposal(ctx, types.MustNewProposal(text, 11, member.ID, testTime.Add(time.Hour)))
			k.SetVote(ctx, types.NewVote(11, voters[0], types.VOTE_TYPE_YES))
			kept := a.AppCodec().MustMarshal(committee.ExportGenesis(ctx, k))

			// Reverse insertion order and interleave proposal IDs across committees.
			for _, tc := range []struct {
				id        uint64
				denom     string
				proposals []uint64
			}{
				{1000, "other", []uint64{7}},
				{257, "swp", []uint64{1}},
				{9, hardDenom, []uint64{50, 2}},
				{5, "unused", nil},
			} {
				base := *member.BaseCommittee
				base.ID = tc.id
				k.SetCommittee(ctx, &types.TokenCommittee{
					BaseCommittee: &base, Quorum: sdk.MustNewDecFromStr("0.1"), TallyDenom: tc.denom,
				})
				for _, id := range tc.proposals {
					k.SetProposal(ctx, types.MustNewProposal(text, id, tc.id, testTime.Add(time.Hour)))
				}
			}
			k.SetVote(ctx, types.NewVote(2, voters[0], types.VOTE_TYPE_YES))
			k.SetVote(ctx, types.NewVote(2, voters[1], types.VOTE_TYPE_NO))
			k.SetVote(ctx, types.NewVote(2, voters[2], types.VOTE_TYPE_ABSTAIN))
			k.SetVote(ctx, types.NewVote(1, voters[0], types.VOTE_TYPE_YES))
			// A raw legacy record can still be queried, but cannot accept new
			// proposals, votes or live tally requests.
			_, err := k.SubmitProposal(ctx, voters[0], 9, text)
			require.ErrorIs(t, err, types.ErrUnknownCommittee)
			require.ErrorIs(t, k.AddVote(ctx, 2, voters[0], types.VOTE_TYPE_YES), types.ErrUnknownCommittee)
			_, found := k.GetProposalTallyResponse(ctx, 2)
			require.False(t, found)

			ctx = ctx.WithEventManager(sdk.NewEventManager())
			runCommitteeMigrations(t, a, ctx, from)
			require.Equal(t, kept, a.AppCodec().MustMarshal(committee.ExportGenesis(ctx, k)))

			events := ctx.EventManager().Events()
			require.Len(t, events, 4)
			for i, want := range []struct {
				committee, proposal        uint64
				yes, no, current, possible int64
			}{
				{9, 2, 7, 3, 11, 16},
				{9, 50, 0, 0, 0, 16},
				{257, 1, 2, 0, 2, 2},
				{1000, 7, 0, 0, 0, 0},
			} {
				tally := types.QueryTallyResponse{
					ProposalID: want.proposal, VoteThreshold: sdk.OneDec(), Quorum: sdk.MustNewDecFromStr("0.1"),
					YesVotes: sdk.NewDec(want.yes), NoVotes: sdk.NewDec(want.no),
					CurrentVotes: sdk.NewDec(want.current), PossibleVotes: sdk.NewDec(want.possible),
				}
				require.Equal(t, sdk.NewEvent(types.EventTypeProposalClose,
					sdk.NewAttribute(types.AttributeKeyCommitteeID, fmt.Sprint(want.committee)),
					sdk.NewAttribute(types.AttributeKeyProposalID, fmt.Sprint(want.proposal)),
					sdk.NewAttribute(types.AttributeKeyProposalTally, string(a.AppCodec().MustMarshalJSON(&tally))),
					sdk.NewAttribute(types.AttributeKeyProposalOutcome, types.Failed.String()),
				), events[i])
			}
			for i, voter := range voters {
				require.Equal(t, coins[i], bank.GetAllBalances(ctx, voter))
			}
			require.Equal(t, sdk.NewInt64Coin(hardDenom, 16), bank.GetSupply(ctx, hardDenom))
			require.Equal(t, sdk.NewInt64Coin("swp", 2), bank.GetSupply(ctx, "swp"))

			// No token committees left, even if the migration is called again.
			runCommitteeMigrations(t, a, ctx, 5)
			runCommitteeMigrations(t, a, ctx, 6)
			require.Equal(t, kept, a.AppCodec().MustMarshal(committee.ExportGenesis(ctx, k)))
			require.Equal(t, events, ctx.EventManager().Events())
		})
	}
}
