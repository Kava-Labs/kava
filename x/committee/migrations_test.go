package committee_test

import (
	"testing"
	"time"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/module"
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
)

func TestRetiredParamsPermissions(t *testing.T) {
	t.Run("bep3", func(t *testing.T) { testRetiredParamsPermissions(t, bep3.ModuleName, "AssetParams") })
	t.Run("kavadist", func(t *testing.T) { testRetiredParamsPermissions(t, kavadist.ModuleName, "Active") })
	t.Run("incentive", func(t *testing.T) { testRetiredParamsPermissions(t, incentive.ModuleName, "ClaimEnd") })
	t.Run("savings", func(t *testing.T) { testRetiredParamsPermissions(t, savings.ModuleName, "SupportedDenoms") })
}

func testRetiredParamsPermissions(t *testing.T, subspace, key string) {
	a := app.NewTestApp()
	ctx := a.NewContext(true, tmproto.Header{})
	keeper := a.GetCommitteeKeeper()
	retired := types.AllowedParamsChange{Subspace: subspace, Key: key}
	other := types.AllowedParamsChange{Subspace: "hard", Key: "Markets", SingleSubparamAllowedAttrs: []string{"active"}}
	com := types.MustNewTokenCommittee(7, "test", []sdk.AccAddress{sdk.AccAddress("a committee member!!")},
		[]types.Permission{
			&types.TextPermission{},
			&types.ParamsChangePermission{AllowedParamsChanges: types.AllowedParamsChanges{
				other, retired,
			}},
			&types.SoftwareUpgradePermission{},
		}, sdk.OneDec(), time.Hour, types.TALLY_OPTION_DEADLINE, sdk.OneDec(), "hard")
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
	t.Run("from v1", func(t *testing.T) { testCommitteeParamMigrations(t, 1) })
	t.Run("from v2", func(t *testing.T) { testCommitteeParamMigrations(t, 2) })
	t.Run("from v3", func(t *testing.T) { testCommitteeParamMigrations(t, 3) })
	t.Run("from v4", func(t *testing.T) { testCommitteeParamMigrations(t, 4) })
}

func testCommitteeParamMigrations(t *testing.T, from uint64) {
	a := app.NewTestApp()
	ctx := a.NewContext(true, tmproto.Header{Time: testTime})
	k := a.GetCommitteeKeeper()
	member := sdk.AccAddress("a committee member!!")
	retired := types.AllowedParamsChange{Subspace: savings.ModuleName, Key: "SupportedDenoms"}
	if from >= 4 {
		retired = types.AllowedParamsChange{Subspace: bep3.ModuleName, Key: "AssetParams"}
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
	k.SetCommittee(ctx, types.MustNewTokenCommittee(2, "token", []sdk.AccAddress{member},
		[]types.Permission{onlyRetired}, sdk.OneDec(), time.Hour, types.TALLY_OPTION_DEADLINE, sdk.OneDec(), "hard"))

	// A passing proposal was already queued when the upgrade started.
	enable := proposal.NewParamChange(live.Subspace, live.Key, "true")
	mixed := proposal.NewParameterChangeProposal("Update", "Update both subspaces", []proposal.ParamChange{
		enable, proposal.NewParamChange(retired.Subspace, retired.Key, `["ukava"]`),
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
	manager := module.NewManager(committee.NewAppModule(k, a.GetAccountKeeper()))
	cfg := module.NewConfigurator(a.AppCodec(), grpc.NewServer(), grpc.NewServer())
	manager.RegisterServices(cfg)
	versions, err := manager.RunMigrations(ctx, cfg, module.VersionMap{types.ModuleName: from})
	require.NoError(t, err)
	require.Equal(t, module.VersionMap{types.ModuleName: 5}, versions)

	gs := committee.ExportGenesis(ctx, k)
	require.NoError(t, gs.Validate())
	committees := gs.GetCommittees()
	require.Len(t, committees, 2)
	require.Equal(t, want, committees[0].GetPermissions())
	require.Empty(t, committees[1].GetPermissions())
	require.Len(t, gs.Proposals, 1)
	require.Len(t, gs.Votes, 1)
}
