package keeper

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/x/committee/types"
)

// RetireTokenCommittees closes every outstanding token proposal without
// enacting it. Both getters finish iterating in ID order before any deletion.
func (k Keeper) RetireTokenCommittees(ctx sdk.Context, bank types.BankKeeper) error {
	for _, com := range k.GetCommittees(ctx) {
		token, ok := com.(*types.TokenCommittee)
		if !ok {
			continue
		}
		if err := sdk.ValidateDenom(token.TallyDenom); err != nil {
			return fmt.Errorf("committee %d tally denomination: %w", token.ID, err)
		}
		for _, proposal := range k.GetProposalsByCommittee(ctx, token.ID) {
			tally := k.finalTokenTally(ctx, bank, token, proposal.ID)
			k.closeProposal(ctx, proposal, types.Failed, tally)
		}
		k.DeleteCommittee(ctx, token.ID)
	}
	return nil
}

// Preserve the pre-retirement proposal_close event. Each voter's bank
// balance counts toward participation, including abstentions. No quorum or
// threshold can trigger execution during the migration.
func (k Keeper) finalTokenTally(
	ctx sdk.Context, bank types.BankKeeper, token *types.TokenCommittee, id uint64,
) *types.QueryTallyResponse {
	tally := &types.QueryTallyResponse{
		ProposalID:    id,
		YesVotes:      sdk.ZeroDec(),
		NoVotes:       sdk.ZeroDec(),
		CurrentVotes:  sdk.ZeroDec(),
		PossibleVotes: sdk.NewDecFromInt(bank.GetSupply(ctx, token.TallyDenom).Amount),
		VoteThreshold: token.VoteThreshold,
		Quorum:        token.Quorum,
	}
	for _, vote := range k.GetVotesByProposal(ctx, id) {
		weight := sdk.NewDecFromInt(bank.GetBalance(ctx, vote.Voter, token.TallyDenom).Amount)
		tally.CurrentVotes = tally.CurrentVotes.Add(weight)
		switch vote.VoteType {
		case types.VOTE_TYPE_YES:
			tally.YesVotes = tally.YesVotes.Add(weight)
		case types.VOTE_TYPE_NO:
			tally.NoVotes = tally.NoVotes.Add(weight)
		}
	}
	return tally
}
