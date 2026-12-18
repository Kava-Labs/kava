package committee_test

import (
	"testing"
	"time"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/committee"
	"github.com/kava-labs/kava/x/committee/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
)

func TestRetiredParamsPermissions(t *testing.T) {
	a := app.NewTestApp()
	ctx := a.NewContext(true, tmproto.Header{})
	keeper := a.GetCommitteeKeeper()
	retired := types.AllowedParamsChange{Subspace: kavadist.ModuleName, Key: "Active"}
	other := types.AllowedParamsChange{Subspace: "hard", Key: "Markets", SingleSubparamAllowedAttrs: []string{"active"}}
	com := types.MustNewTokenCommittee(7, "test", []sdk.AccAddress{sdk.AccAddress("a committee member!!")},
		[]types.Permission{
			&types.ParamsChangePermission{AllowedParamsChanges: types.AllowedParamsChanges{retired}},
			&types.TextPermission{},
			&types.ParamsChangePermission{AllowedParamsChanges: types.AllowedParamsChanges{
				retired, other, {Subspace: kavadist.ModuleName, Key: "Periods"}, retired,
			}},
			&types.SoftwareUpgradePermission{},
		}, sdk.OneDec(), time.Hour, types.TALLY_OPTION_DEADLINE, sdk.OneDec(), "hard")
	// A v1 proposal can still decode, but cannot restore a retired grant.
	change := types.MustNewCommitteeChangeProposal("Restore", "Restore the old committee", com)
	gs := types.NewGenesisState(1, []types.Committee{com}, nil, nil)
	require.ErrorContains(t, gs.Validate(), "kavadist parameters are retired")
	require.ErrorContains(t, committee.AppModuleBasic{}.ValidateGenesis(
		a.AppCodec(), nil, a.AppCodec().MustMarshalJSON(gs)), "kavadist parameters are retired")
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

	// Reload the proposal to exercise the stored Any rather than its cached value.
	var queued types.CommitteeChangeProposal
	a.AppCodec().MustUnmarshal(a.AppCodec().MustMarshal(&change), &queued)
	handler := committee.NewProposalHandler(keeper)
	require.ErrorIs(t, handler(ctx, &queued), types.ErrInvalidPubProposal)
	got, found := keeper.GetCommittee(ctx, com.ID)
	require.True(t, found)
	require.Equal(t, want, got.GetPermissions())
}
