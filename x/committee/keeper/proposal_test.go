package keeper_test

import (
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"

	"github.com/kava-labs/kava/app"
	// cdptypes "github.com/kava-labs/kava/x/cdp/types"

	"github.com/kava-labs/kava/x/committee/testutil"
	"github.com/kava-labs/kava/x/committee/types"
	// "github.com/kava-labs/kava/x/pricefeed"
)

// func newCDPGenesisState(params cdptypes.Params) app.GenesisState {
// 	genesis := cdptypes.DefaultGenesisState()
// 	genesis.Params = params
// 	return app.GenesisState{cdptypes.ModuleName: cdptypes.ModuleCdc.MustMarshalJSON(genesis)}
// }

// func newPricefeedGenState(assets []string, prices []sdk.Dec) app.GenesisState {
// 	if len(assets) != len(prices) {
// 		panic("assets and prices must be the same length")
// 	}
// 	pfGenesis := pricefeed.DefaultGenesisState()

// 	for i := range assets {
// 		pfGenesis.Params.Markets = append(
// 			pfGenesis.Params.Markets,
// 			pricefeed.Market{
// 				MarketID: assets[i] + ":usd", BaseAsset: assets[i], QuoteAsset: "usd", Oracles: []sdk.AccAddress{}, Active: true,
// 			})
// 		pfGenesis.PostedPrices = append(
// 			pfGenesis.PostedPrices,
// 			pricefeed.PostedPrice{
// 				MarketID:      assets[i] + ":usd",
// 				OracleAddress: sdk.AccAddress{},
// 				Price:         prices[i],
// 				Expiry:        time.Date(1998, 1, 1, 0, 0, 0, 0, time.UTC),
// 			})
// 	}
// 	return app.GenesisState{pricefeed.ModuleName: pricefeed.ModuleCdc.MustMarshalJSON(pfGenesis)}
// }

// func (suite *keeperTestSuite) TestSubmitProposal() {
// 	defaultCommitteeID := uint64(12)
// 	normalCom := types.BaseCommittee{
// 		ID:               defaultCommitteeID,
// 		Description:      "This committee is for testing.",
// 		Members:          suite.Addresses[:2],
// 		Permissions:      []types.Permission{&types.GodPermission{}},
// 		VoteThreshold:    testutil.D("0.667"),
// 		ProposalDuration: time.Hour * 24 * 7,
// 		TallyOption:      types.TALLY_OPTION_FIRST_PAST_THE_POST,
// 	}

// 	noPermissionsCom := normalCom
// 	noPermissionsCom.Permissions = []types.Permission{}

// 	paramChangePermissionsCom := normalCom
// 	paramChangePermissionsCom.Permissions = []types.Permission{
// 		types.paramsproposalbParamChangePermission{
// 			AllowedParams: types.AllowedParams{
// 				{Subspace: cdptypes.ModuleName, Key: string(cdptypes.KeyDebtThreshold)},
// 				{Subspace: cdptypes.ModuleName, Key: string(cdptypes.KeyCollateralParams)},
// 			},
// 			AllowedCollateralParams: types.AllowedCollateralParams{
// 				types.AllowedCollateralParam{
// 					Type:         "bnb-a",
// 					DebtLimit:    true,
// 					StabilityFee: true,
// 				},
// 			},
// 		},
// 	}

// 	testCP := cdptypes.CollateralParams{{
// 		Denom:               "bnb",
// 		Type:                "bnb-a",
// 		LiquidationRatio:    testutil.D("1.5"),
// 		DebtLimit:           testutil.C("usdx", 1000000000000),
// 		StabilityFee:        testutil.D("1.000000001547125958"), // %5 apr
// 		LiquidationPenalty:  testutil.D("0.05"),
// 		AuctionSize:         i(100),
// 		Prefix:              0x20,
// 		ConversionFactor:    i(6),
// 		LiquidationMarketID: "bnb:usd",
// 		SpotMarketID:        "bnb:usd",
// 	}}
// 	testCDPParams := cdptypes.DefaultParams()
// 	testCDPParams.CollateralParams = testCP
// 	testCDPParams.GlobalDebtLimit = testCP[0].DebtLimit

// 	newValidCP := make(cdptypes.CollateralParams, len(testCP))
// 	copy(newValidCP, testCP)
// 	newValidCP[0].DebtLimit = testutil.C("usdx", 500000000000)

// 	newInvalidCP := make(cdptypes.CollateralParams, len(testCP))
// 	copy(newInvalidCP, testCP)
// 	newInvalidCP[0].SpotMarketID = "btc:usd"

// 	testcases := []struct {
// 		name        string
// 		committee   types.BaseCommittee
// 		pubProposal types.PubProposal
// 		proposer    sdk.AccAddress
// 		committeeID uint64
// 		expectErr   bool
// 	}{
// 		{
// 			name:        "normal text proposal",
// 			committee:   normalCom,
// 			pubProposal: govtypes.NewTextProposal("A Title", "A description of this proposal."),
// 			proposer:    normalCom.Members[0],
// 			committeeID: normalCom.ID,
// 			expectErr:   false,
// 		},
// 		{
// 			name:      "normal param change proposal",
// 			committee: normalCom,
// 			pubProposal: paramsproposal.NewParameterChangeProposal(
// 				"A Title", "A description of this proposal.",
// 				[]paramsproposal.ParamChange{
// 					{
// 						Subspace: "cdp", Key: string(cdptypes.KeyDebtThreshold), Value: string(suite.app.Codec().MustMarshalJSON(i(1000000))),
// 					},
// 				},
// 			),
// 			proposer:    normalCom.Members[0],
// 			committeeID: normalCom.ID,
// 			expectErr:   false,
// 		},
// 		{
// 			name:        "invalid proposal",
// 			committee:   normalCom,
// 			pubProposal: nil,
// 			proposer:    normalCom.Members[0],
// 			committeeID: normalCom.ID,
// 			expectErr:   true,
// 		},
// 		{
// 			name: "missing committee",
// 			// no committee
// 			pubProposal: govtypes.NewTextProposal("A Title", "A description of this proposal."),
// 			proposer:    suite.Addresses[0],
// 			committeeID: 0,
// 			expectErr:   true,
// 		},
// 		{
// 			name:        "not a member",
// 			committee:   normalCom,
// 			pubProposal: govtypes.NewTextProposal("A Title", "A description of this proposal."),
// 			proposer:    suite.Addresses[4],
// 			committeeID: normalCom.ID,
// 			expectErr:   true,
// 		},
// 		{
// 			name:        "not enough permissions",
// 			committee:   noPermissionsCom,
// 			pubProposal: govtypes.NewTextProposal("A Title", "A description of this proposal."),
// 			proposer:    noPermissionsCom.Members[0],
// 			committeeID: noPermissionsCom.ID,
// 			expectErr:   true,
// 		},
// 		{
// 			name:      "valid sub param change",
// 			committee: paramChangePermissionsCom,
// 			pubProposal: paramsproposal.NewParameterChangeProposal(
// 				"A Title", "A description of this proposal.",
// 				[]paramsproposal.ParamChange{
// 					{
// 						Subspace: "cdp",
// 						Key:      string(cdptypes.KeyDebtThreshold),
// 						Value:    string(suite.app.Codec().MustMarshalJSON(i(1000000000))),
// 					},
// 					{
// 						Subspace: "cdp",
// 						Key:      string(cdptypes.KeyCollateralParams),
// 						Value:    string(suite.app.Codec().MustMarshalJSON(newValidCP)),
// 					},
// 				},
// 			),
// 			proposer:    paramChangePermissionsCom.Members[0],
// 			committeeID: paramChangePermissionsCom.ID,
// 			expectErr:   false,
// 		},
// 		{
// 			name:      "invalid sub param change permission",
// 			committee: paramChangePermissionsCom,
// 			pubProposal: paramsproposal.NewParameterChangeProposal(
// 				"A Title", "A description of this proposal.",
// 				[]paramsproposal.ParamChange{
// 					{
// 						Subspace: "cdp",
// 						Key:      string(cdptypes.KeyDebtThreshold),
// 						Value:    string(suite.app.Codec().MustMarshalJSON(i(1000000000))),
// 					},
// 					{
// 						Subspace: "cdp",
// 						Key:      string(cdptypes.KeyCollateralParams),
// 						Value:    string(suite.app.Codec().MustMarshalJSON(newInvalidCP)),
// 					},
// 				},
// 			),
// 			proposer:    paramChangePermissionsCom.Members[0],
// 			committeeID: paramChangePermissionsCom.ID,
// 			expectErr:   true,
// 		},
// 	}

// 	for _, tc := range testcases {
// 		suite.Run(tc.name, func() {
// 			// Create local testApp because suite doesn't run the SetupTest function for subtests
// 			tApp := app.NewTestApp()
// 			keeper := tApp.GetCommitteeKeeper()
// 			ctx := tApp.NewContext(true, tmproto.Header{})
// 			tApp.InitializeFromGenesisStates(
// 				newPricefeedGenState([]string{"bnb"}, []sdk.Dec{testutil.D("15.01")}),
// 				newCDPGenesisState(testCDPParams),
// 			)
// 			// Cast BaseCommittee to MemberCommittee (if required) to meet Committee interface requirement
// 			if tc.committee.ID == defaultCommitteeID {
// 				keeper.SetCommittee(ctx, types.MustNewMemberCommittee(
// 			}

// 			id, err := keeper.SubmitProposal(ctx, tc.proposer, tc.committeeID, tc.pubProposal)

// 			if tc.expectErr {
// 				suite.NotNil(err)
// 			} else {
// 				suite.NoError(err)
// 				pr, found := keeper.GetProposal(ctx, id)
// 				suite.True(found)
// 				suite.Equal(tc.committeeID, pr.CommitteeID)
// 				suite.Equal(ctx.BlockTime().Add(tc.committee.GetProposalDuration()), pr.Deadline)
// 			}
// 		})
// 	}
// }

func (suite *keeperTestSuite) TestAddVote() {
	memberCom := types.MustNewMemberCommittee(
		1,
		"This member committee is for testing.",
		suite.Addresses[:2],
		[]types.Permission{&types.GodPermission{}},
		testutil.D("0.667"),
		time.Hour*24*7,
		types.TALLY_OPTION_FIRST_PAST_THE_POST,
	)
	nonMemberAddr := suite.Addresses[4]
	firstBlockTime := time.Date(1998, time.January, 1, 1, 0, 0, 0, time.UTC)

	testcases := []struct {
		name       string
		proposalID uint64
		committee  types.Committee
		voter      sdk.AccAddress
		voteType   types.VoteType
		voteTime   time.Time
		expectErr  bool
	}{
		{
			name:       "normal MemberCommittee",
			committee:  memberCom,
			proposalID: types.DefaultNextProposalID,
			voter:      memberCom.Members[0],
			voteType:   types.VOTE_TYPE_YES,
			expectErr:  false,
		},
		{
			name:       "nonexistent proposal",
			committee:  memberCom,
			proposalID: 9999999,
			voter:      memberCom.Members[0],
			voteType:   types.VOTE_TYPE_YES,
			expectErr:  true,
		},
		{
			name:       "proposal expired",
			committee:  memberCom,
			proposalID: types.DefaultNextProposalID,
			voter:      memberCom.Members[0],
			voteTime:   firstBlockTime.Add(memberCom.ProposalDuration),
			voteType:   types.VOTE_TYPE_YES,
			expectErr:  true,
		},
		{
			name:       "MemberCommittee: voter not committee member",
			committee:  memberCom,
			proposalID: types.DefaultNextProposalID,
			voter:      nonMemberAddr,
			voteType:   types.VOTE_TYPE_YES,
			expectErr:  true,
		},
		{
			name:       "MemberCommittee: voter votes no",
			committee:  memberCom,
			proposalID: types.DefaultNextProposalID,
			voter:      memberCom.Members[0],
			voteType:   types.VOTE_TYPE_NO,
			expectErr:  true,
		},
	}

	for _, tc := range testcases {
		suite.Run(tc.name, func() {
			// Create local testApp because suite doesn't run the SetupTest function for subtests
			tApp := app.NewTestApp()
			keeper := tApp.GetCommitteeKeeper()
			ctx := tApp.NewContext(true, tmproto.Header{Height: 1, Time: firstBlockTime})
			tApp.InitializeFromGenesisStates()

			// setup the committee and proposal
			keeper.SetCommittee(ctx, tc.committee)
			_, err := keeper.SubmitProposal(ctx, tc.committee.GetMembers()[0], tc.committee.GetID(), govv1beta1.NewTextProposal("A Title", "A description of this proposal."))
			suite.NoError(err)

			ctx = ctx.WithBlockTime(tc.voteTime)
			err = keeper.AddVote(ctx, tc.proposalID, tc.voter, tc.voteType)

			if tc.expectErr {
				suite.NotNil(err)
			} else {
				suite.NoError(err)
				_, found := keeper.GetVote(ctx, tc.proposalID, tc.voter)
				suite.True(found)
			}
		})
	}
}

func (suite *keeperTestSuite) TestTallyMemberCommitteeVotes() {
	memberCom := types.MustNewMemberCommittee(
		12,
		"This committee is for testing.",
		suite.Addresses[:5],
		[]types.Permission{&types.GodPermission{}},
		testutil.D("0.667"),
		time.Hour*24*7,
		types.TALLY_OPTION_DEADLINE,
	)
	var defaultProposalID uint64 = 1
	firstBlockTime := time.Date(1998, time.January, 1, 1, 0, 0, 0, time.UTC)

	testcases := []struct {
		name              string
		votes             []types.Vote
		expectedVoteCount sdk.Dec
	}{
		{
			name:              "has 0 votes",
			votes:             []types.Vote{},
			expectedVoteCount: testutil.D("0"),
		},
		{
			name: "has 1 vote",
			votes: []types.Vote{
				{ProposalID: defaultProposalID, Voter: suite.Addresses[0], VoteType: types.VOTE_TYPE_YES},
			},
			expectedVoteCount: testutil.D("1"),
		},
		{
			name: "has multiple votes",
			votes: []types.Vote{
				{ProposalID: defaultProposalID, Voter: suite.Addresses[0], VoteType: types.VOTE_TYPE_YES},
				{ProposalID: defaultProposalID, Voter: suite.Addresses[1], VoteType: types.VOTE_TYPE_YES},
				{ProposalID: defaultProposalID, Voter: suite.Addresses[2], VoteType: types.VOTE_TYPE_YES},
				{ProposalID: defaultProposalID, Voter: suite.Addresses[3], VoteType: types.VOTE_TYPE_YES},
			},
			expectedVoteCount: testutil.D("4"),
		},
	}

	for _, tc := range testcases {
		// Set up test app
		tApp := app.NewTestApp()
		keeper := tApp.GetCommitteeKeeper()
		ctx := tApp.NewContext(true, tmproto.Header{Height: 1, Time: firstBlockTime})

		// Initialize test app with genesis state
		tApp.InitializeFromGenesisStates(
			committeeGenState(
				tApp.AppCodec(),
				[]types.Committee{memberCom},
				[]types.Proposal{types.MustNewProposal(
					govv1beta1.NewTextProposal("A Title", "A description of this proposal."),
					defaultProposalID,
					memberCom.GetID(),
					firstBlockTime.Add(time.Hour*24*7),
				)},
				tc.votes,
			),
		)

		// Check that all votes are counted
		currentVotes := keeper.TallyMemberCommitteeVotes(ctx, defaultProposalID)
		suite.Equal(tc.expectedVoteCount, currentVotes)
	}
}

func (suite *keeperTestSuite) TestGetMemberCommitteeProposalResult() {
	memberCom := types.MustNewMemberCommittee(

		12,
		"This committee is for testing.",
		suite.Addresses[:5],
		[]types.Permission{&types.GodPermission{}},
		testutil.D("0.667"),
		time.Hour*24*7,
		types.TALLY_OPTION_DEADLINE,
	)
	var defaultID uint64 = 1
	firstBlockTime := time.Date(1998, time.January, 1, 1, 0, 0, 0, time.UTC)

	testcases := []struct {
		name           string
		committee      *types.MemberCommittee
		votes          []types.Vote
		proposalPasses bool
	}{
		{
			name:      "enough votes",
			committee: memberCom,
			votes: []types.Vote{
				{ProposalID: defaultID, Voter: suite.Addresses[0], VoteType: types.VOTE_TYPE_YES},
				{ProposalID: defaultID, Voter: suite.Addresses[1], VoteType: types.VOTE_TYPE_YES},
				{ProposalID: defaultID, Voter: suite.Addresses[2], VoteType: types.VOTE_TYPE_YES},
				{ProposalID: defaultID, Voter: suite.Addresses[3], VoteType: types.VOTE_TYPE_YES},
			},
			proposalPasses: true,
		},
		{
			name:      "not enough votes",
			committee: memberCom,
			votes: []types.Vote{
				{ProposalID: defaultID, Voter: suite.Addresses[0], VoteType: types.VOTE_TYPE_YES},
			},
			proposalPasses: false,
		},
	}

	for _, tc := range testcases {
		suite.Run(tc.name, func() {
			// Create local testApp because suite doesn't run the SetupTest function for subtests
			tApp := app.NewTestApp()
			keeper := tApp.GetCommitteeKeeper()
			ctx := tApp.NewContext(true, tmproto.Header{Height: 1, Time: firstBlockTime})

			tApp.InitializeFromGenesisStates(
				committeeGenState(
					tApp.AppCodec(),
					[]types.Committee{tc.committee},
					[]types.Proposal{types.MustNewProposal(
						govv1beta1.NewTextProposal("A Title", "A description of this proposal."),
						defaultID,
						tc.committee.GetID(),
						firstBlockTime.Add(time.Hour*24*7),
					)},
					tc.votes,
				),
			)

			proposalPasses := keeper.GetMemberCommitteeProposalResult(ctx, defaultID, tc.committee)
			suite.Equal(tc.proposalPasses, proposalPasses)
		})
	}
}

func (suite *keeperTestSuite) TestCloseProposal() {
	memberCom := types.MustNewMemberCommittee(
		12,
		"This committee is for testing.",
		suite.Addresses[:5],
		[]types.Permission{&types.GodPermission{}},
		testutil.D("0.667"),
		time.Hour*24*7,
		types.TALLY_OPTION_DEADLINE,
	)

	var proposalID uint64 = 1
	firstBlockTime := time.Date(1998, time.January, 1, 1, 0, 0, 0, time.UTC)

	tApp := app.NewTestApp()
	keeper := tApp.GetCommitteeKeeper()
	ctx := tApp.NewContext(true, tmproto.Header{Height: 1, Time: firstBlockTime})

	tApp.InitializeFromGenesisStates(
		committeeGenState(
			tApp.AppCodec(),
			[]types.Committee{memberCom},
			[]types.Proposal{types.MustNewProposal(
				govv1beta1.NewTextProposal("A Title", "A description of this proposal."),
				proposalID,
				memberCom.GetID(),
				firstBlockTime.Add(time.Hour*24*7),
			)},
			[]types.Vote{},
		),
	)

	// Confirm proposal exists
	proposal, found := keeper.GetProposal(ctx, proposalID)
	suite.True(found)

	// Close proposal
	keeper.CloseProposal(ctx, proposal, types.Passed)

	events := ctx.EventManager().Events()
	event := events[0]
	suite.Require().Equal("proposal_close", event.Type)

	hasProposalTallyAttr := false
	for _, attr := range event.Attributes {
		if string(attr.GetKey()) == "proposal_tally" {
			hasProposalTallyAttr = true
			valueStr := string(attr.GetValue())
			suite.Contains(valueStr, "proposal_id")
			suite.Contains(valueStr, "yes_votes")
			suite.Contains(valueStr, "current_votes")
			suite.Contains(valueStr, "possible_votes")
			suite.Contains(valueStr, "vote_threshold")
			suite.Contains(valueStr, "quorum")
		}
	}
	suite.Require().True(hasProposalTallyAttr)

	// Confirm proposal doesn't exist
	_, found = keeper.GetProposal(ctx, proposalID)
	suite.False(found)
}

func committeeGenState(cdc codec.Codec, committees []types.Committee, proposals []types.Proposal, votes []types.Vote) app.GenesisState {
	gs := types.NewGenesisState(
		uint64(len(proposals)+1),
		committees,
		proposals,
		votes,
	)
	return app.GenesisState{types.ModuleName: cdc.MustMarshalJSON(gs)}
}

type UnregisteredPubProposal struct {
	govv1beta1.TextProposal
}

func (UnregisteredPubProposal) ProposalRoute() string { return "unregistered" }
func (UnregisteredPubProposal) ProposalType() string  { return "unregistered" }

var _ types.PubProposal = &UnregisteredPubProposal{}

// func (suite *keeperTestSuite) TestValidatePubProposal() {

// 	testcases := []struct {
// 		name        string
// 		pubProposal types.PubProposal
// 		expectErr   bool
// 	}{
// 		{
// 			name:        "valid (text proposal)",
// 			pubProposal: govtypes.NewTextProposal("A Title", "A description of this proposal."),
// 			expectErr:   false,
// 		},
// 		{
// 			name: "valid (param change proposal)",
// 			pubProposal: paramsproposal.NewParameterChangeProposal(
// 				"Change the debt limit",
// 				"This proposal changes the debt limit of the cdp module.",
// 				[]paramsproposal.ParamChange{{
// 					Subspace: cdptypes.ModuleName,
// 					Key:      string(cdptypes.KeyGlobalDebtLimit),
// 					Value:    string(types.ModuleCdc.MustMarshalJSON(c("usdx", 100000000000))),
// 				}},
// 			),
// 			expectErr: false,
// 		},
// 		{
// 			name:        "invalid (missing title)",
// 			pubProposal: govtypes.TextProposal{Description: "A description of this proposal."},
// 			expectErr:   true,
// 		},
// 		{
// 			name:        "invalid (unregistered)",
// 			pubProposal: UnregisteredPubProposal{govtypes.TextProposal{Title: "A Title", Description: "A description of this proposal."}},
// 			expectErr:   true,
// 		},
// 		{
// 			name:        "invalid (nil)",
// 			pubProposal: nil,
// 			expectErr:   true,
// 		},
// 		{
// 			name: "invalid (proposal handler fails)",
// 			pubProposal: paramsproposal.NewParameterChangeProposal(
// 				"A Title",
// 				"A description of this proposal.",
// 				[]paramsproposal.ParamChange{{
// 					Subspace: "nonsense-subspace",
// 					Key:      "nonsense-key",
// 					Value:    "nonsense-value",
// 				}},
// 			),
// 			expectErr: true,
// 		},
// 		{
// 			name: "invalid (proposal handler panics)",
// 			pubProposal: paramsproposal.NewParameterChangeProposal(
// 				"A Title",
// 				"A description of this proposal.",
// 				[]paramsproposal.ParamChange{{
// 					Subspace: cdptypes.ModuleName,
// 					Key:      "nonsense-key", // a valid Subspace but invalid Key will trigger a panic in the paramchange propsal handler
// 					Value:    "nonsense-value",
// 				}},
// 			),
// 			expectErr: true,
// 		},
// 		{
// 			name: "invalid (proposal handler fails - invalid json)",
// 			pubProposal: paramsproposal.NewParameterChangeProposal(
// 				"A Title",
// 				"A description of this proposal.",
// 				[]paramsproposal.ParamChange{{
// 					Subspace: cdptypes.ModuleName,
// 					Key:      string(cdptypes.KeyGlobalDebtLimit),
// 					Value:    `{"denom": "usdx",`,
// 				}},
// 			),
// 			expectErr: true,
// 		},
// 	}

// 	for _, tc := range testcases {
// 		suite.Run(tc.name, func() {
// 			err := suite.keeper.ValidatePubProposal(suite.ctx, tc.pubProposal)
// 			if tc.expectErr {
// 				suite.NotNil(err)
// 			} else {
// 				suite.NoError(err)
// 			}
// 		})
// 	}
// }
