package app

import (
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	gov "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	change "github.com/cosmos/cosmos-sdk/x/params/types/proposal"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	committee "github.com/kava-labs/kava/x/committee/types"
	issuance "github.com/kava-labs/kava/x/issuance/types"
	swap "github.com/kava-labs/kava/x/swap/types"
)

func swapParamChanges() []change.ParamChange {
	return []change.ParamChange{
		change.NewParamChange("swap", "SwapFee", `"0.012300000000000000"`),
		change.NewParamChange("swap", "AllowedPools", `[{"token_a":"ukava","token_b":"usdx"}]`),
	}
}

// Proposal 219 bundled Issuance and Swap changes. Neither governance nor an
// unrestricted member committee may partially apply such a proposal at cutover.
func TestV029SwapGovernance(t *testing.T) {
	g := internalTestnetGenesis(t)
	run := newProtocolAppRunner(t, g.ChainID, MakeEncodingConfig())
	run(func(app *App) {
		header, votes := initInternalTestnet(t, app, g)
		ctx := nextProtocolBlock(t, app, &header, votes)
		k := app.committeeKeeper
		members := k.GetCommittees(ctx)
		god, found := k.GetCommittee(ctx, 3)
		require.True(t, found)
		member := god.GetMembers()[0]
		opening := app.bankKeeper.GetBalance(ctx, member, "ukava")
		issuanceParams := app.issuanceKeeper.GetParams(ctx)
		require.NotEmpty(t, issuanceParams.Assets)
		live := change.NewParamChange(issuance.ModuleName, string(issuance.KeyAssets), `[]`)
		control := change.NewParameterChangeProposal("Assets", "Edit Issuance", []change.ParamChange{live})
		require.NoError(t, k.ValidatePubProposal(ctx, control))
		authority := app.govKeeper.GetGovernanceAccount(ctx).GetAddress().String()
		changes := swapParamChanges()
		rules := make(committee.AllowedParamsChanges, len(changes))
		for i, retired := range changes {
			rules[i] = committee.AllowedParamsChange{Subspace: retired.Subspace, Key: retired.Key}
			content := change.NewParameterChangeProposal("Update", "Edit both subspaces", []change.ParamChange{live, retired})
			msg, err := gov.NewLegacyContent(content, authority)
			require.NoError(t, err)
			queueV029Proposal(t, app, ctx, member, uint64(i+1), msg)
			id, err := k.StoreNewProposal(ctx, content, god.GetID(), ctx.BlockTime().Add(time.Second))
			require.NoError(t, err)
			k.SetVote(ctx, committee.NewVote(id, member, committee.VOTE_TYPE_YES))
		}
		// Removing explicit Swap permissions must leave GodPermission intact.
		god.SetPermissions(append(god.GetPermissions(), &committee.ParamsChangePermission{AllowedParamsChanges: rules}))
		k.SetCommittee(ctx, god)
		old := ctx.KVStore(app.keys[params.StoreKey])
		old.Set([]byte("swap/SwapFee"), []byte(`"0.003000000000000000"`))
		old.Set([]byte("swap/AllowedPools"), []byte(`[]`))
		versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
		versions[swap.ModuleName], versions[committee.ModuleName] = 1, 6
		app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, upgrade.Plan{Name: t.Name(), Height: header.Height + 1}))
		calls := registerRehearsalUpgrade(app, t.Name())
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()

		ctx = nextProtocolBlock(t, app, &header, votes)
		require.Equal(t, 1, *calls)
		require.Equal(t, members, k.GetCommittees(ctx))
		require.Empty(t, k.GetProposals(ctx))
		require.Empty(t, k.GetVotes(ctx))
		require.Equal(t, issuanceParams, app.issuanceKeeper.GetParams(ctx))
		requireSwapRetired(t, app, ctx)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()

		ctx = app.NewContext(true, header)
		for i, retired := range changes {
			p, found := app.govKeeper.GetProposal(ctx, uint64(i+1))
			require.True(t, found)
			require.Equal(t, gov.StatusFailed, p.Status)
			msgs, err := p.GetMsgs()
			require.NoError(t, err)
			content, err := gov.LegacyContentFromMessage(msgs[0].(*gov.MsgExecLegacyContent))
			require.NoError(t, err)
			require.Equal(t, []change.ParamChange{live, retired}, content.(*change.ParameterChangeProposal).Changes)
			_, err = k.SubmitProposal(ctx, member, god.GetID(), content)
			require.ErrorIs(t, err, change.ErrUnknownSubspace)
			_, err = app.govKeeper.SubmitProposal(ctx, msgs, "", "Update", "Edit both subspaces", member)
			require.ErrorIs(t, err, govtypes.ErrInvalidProposalContent)
		}
		require.Equal(t, opening, app.bankKeeper.GetBalance(ctx, member, "ukava"))
		require.Equal(t, issuanceParams, app.issuanceKeeper.GetParams(ctx))
		requireSwapRetired(t, app, ctx)
	})
}
