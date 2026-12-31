package app

import (
	"encoding/hex"
	"fmt"
	"slices"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	mint "github.com/cosmos/cosmos-sdk/x/mint/types"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	proposal "github.com/cosmos/cosmos-sdk/x/params/types/proposal"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	evm "github.com/evmos/ethermint/x/evm/types"
	"github.com/stretchr/testify/require"

	committee "github.com/kava-labs/kava/x/committee/types"
	community "github.com/kava-labs/kava/x/community/types"
	incentive "github.com/kava-labs/kava/x/incentive/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

func retiredSigningURLs() []string {
	return append(incentive.ClaimMsgTypeURLs(),
		"/kava.liquid.v1beta1.MsgMintDerivative",
		"/kava.router.v1beta1.MsgMintDeposit",
		"/kava.router.v1beta1.MsgDelegateMintDeposit",
		"/kava.earn.v1beta1.MsgDeposit",
		"/kava.savings.v1beta1.MsgDeposit",
		"/kava.bep3.v1beta1.MsgCreateAtomicSwap",
		"/kava.bep3.v1beta1.MsgClaimAtomicSwap",
		"/kava.bep3.v1beta1.MsgRefundAtomicSwap",
		"/kava.swap.v1beta1.MsgDeposit",
		"/kava.swap.v1beta1.MsgWithdraw",
		"/kava.swap.v1beta1.MsgSwapExactForTokens",
		"/kava.swap.v1beta1.MsgSwapForExactTokens",
	)
}

// Run the unchanged payout on a discarded copy of the prior commit with the
// next block's exact timestamp. Distribution consumes the fee collector later
// in BeginBlock, so check the transfer itself as well as the committed state.
func expectRewardBlock(
	t *testing.T, app *App, before sdk.Context, endCredits map[string]sdk.Coins,
) func(sdk.Context, []abci.Event) {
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
	// A prior unbonding or a final commission can pay these accounts in
	// EndBlock, too late to fund this block's staking payout.
	wantPool := bk.GetAllBalances(ref, pool).Add(endCredits[community.ModuleName]...)
	wantState := ck.GetStakingRewardsState(ref)
	wantParams, ok := ck.GetParams(before)
	require.True(t, ok)
	wantSupply := bk.GetSupply(before, denom)
	wantDist := bk.GetAllBalances(before, dist).Add(endCredits[kavadist.KavaDistMacc]...)
	wantFund := bk.GetAllBalances(before, fund).Add(endCredits[kavadist.FundModuleAccount]...)
	wantMint, wantTax := app.mintKeeper.GetParams(before), app.distrKeeper.GetCommunityTax(before)

	checkAccounts := expectRewardAccounts(t, app, before)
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
		checkAccounts(ctx)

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

func expectRewardAccounts(t *testing.T, app *App, before sdk.Context) func(sdk.Context) {
	t.Helper()
	// Preserve the order and full signing schema of every unrelated EIP-712 message.
	wantEVM := app.evmKeeper.GetParams(before)
	allowed := wantEVM.EIP712AllowedMsgs
	wantEVM.EIP712AllowedMsgs = nil
	retired := retiredSigningURLs()
	for _, msg := range allowed {
		if !slices.Contains(retired, msg.MsgTypeUrl) {
			wantEVM.EIP712AllowedMsgs = append(wantEVM.EIP712AllowedMsgs, msg)
		}
	}
	if wantEVM.EIP712AllowedMsgFromMsgType("/kava.liquid.v1beta1.MsgBurnDerivative") != nil &&
		wantEVM.EIP712AllowedMsgFromMsgType("/kava.liquid.v1beta1.MsgBurnUndelegate") == nil {
		wantEVM.EIP712AllowedMsgs = append(wantEVM.EIP712AllowedMsgs, burnUndelegateSigning())
	}

	// The upgrade must preserve the Liquid account and its number, including
	// the case where a chain has never created one.
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
	wantLiquid := app.accountKeeper.GetAccount(before, backer)
	if wantLiquid != nil {
		wantLiquid.(*authtypes.ModuleAccount).Permissions = []string{authtypes.Burner}
	}

	return func(ctx sdk.Context) {
		t.Helper()
		requireRetiredKavaDist(t, app, ctx)
		requireRetiredIncentive(t, app, ctx)
		requireRetiredSubspace(t, app, ctx, savings.ModuleName)
		require.Equal(t, wantLiquid, app.accountKeeper.GetAccount(ctx, backer))
		require.Equal(t, wantEVM, app.evmKeeper.GetParams(ctx))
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
		case kavadist.ModuleName, "inflation_stop", incentive.ModuleName, "claim_reward",
			"new_reward_period", "new_claim_period", "claim_period_expiry":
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
	requireRetiredSubspace(t, app, ctx, kavadist.ModuleName)
	requireNoKeys(t, app, ctx, kavadist.StoreKey, nil)
}

func requireRetiredIncentive(t *testing.T, app *App, ctx sdk.Context) {
	t.Helper()
	requireRetiredSubspace(t, app, ctx, incentive.ModuleName)
	requireNoKeys(t, app, ctx, incentive.StoreKey, nil)
	versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
	require.Equal(t, uint64(2), versions[incentive.ModuleName])
	params := app.evmKeeper.GetParams(ctx)
	for _, url := range incentive.ClaimMsgTypeURLs() {
		require.Nil(t, params.EIP712AllowedMsgFromMsgType(url), "stale EIP-712 authorization for %s", url)
	}
}

func requireRetiredSubspace(t *testing.T, app *App, ctx sdk.Context, name string) {
	t.Helper()
	_, found := app.paramsKeeper.GetSubspace(name)
	require.False(t, found)
	for _, com := range app.committeeKeeper.GetCommittees(ctx) {
		for _, permission := range com.GetPermissions() {
			if p, ok := permission.(*committee.ParamsChangePermission); ok {
				for _, change := range p.AllowedParamsChanges {
					require.NotEqual(t, name, change.Subspace)
				}
			}
		}
	}
	requireNoKeys(t, app, ctx, params.StoreKey, []byte(name+"/"))
}

func requireNoKeys(t *testing.T, app *App, ctx sdk.Context, store string, prefix []byte) {
	t.Helper()
	iter := sdk.KVStorePrefixIterator(ctx.KVStore(app.keys[store]), prefix)
	hasKeys := iter.Valid()
	require.NoError(t, iter.Close())
	require.False(t, hasKeys, "stale %s keys in %s", prefix, store)
}

func TestV029RewardRetirement(t *testing.T) {
	start := time.Unix(1750000000, 0).UTC()
	testApp := NewTestApp()
	app := &testApp.App
	m := mint.DefaultGenesisState()
	m.Minter.Inflation = sdk.ZeroDec()
	m.Params.InflationMin, m.Params.InflationMax = sdk.ZeroDec(), sdk.ZeroDec()
	owner := sdk.AccAddress("vesting reward owner")
	vested := sdk.NewCoins(sdk.NewInt64Coin("hard", 10))
	auth := NewAuthBankGenesisBuilder().WithSimplePeriodicVestingAccount(owner, vested,
		vesting.Periods{{Length: 60, Amount: vested}}, start.Unix())
	testApp.InitializeFromGenesisStatesWithTime(start, auth.BuildMarshalled(app.appCodec),
		GenesisState{mint.ModuleName: app.appCodec.MustMarshalJSON(m)})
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

	// v0.28.2 HardLiquidityProviderClaim for the vesting owner, worth 9hard.
	// The claim deadline and supply schedule are both still open at upgrade.
	claim, err := hex.DecodeString("0a210a1476657374696e6720726577617264206f776e657212090a0468617264120139")
	require.NoError(t, err)
	ctx.KVStore(app.keys[incentive.StoreKey]).Set(append([]byte{0x04}, owner...), claim)
	old := ctx.KVStore(app.keys[params.StoreKey])
	old.Set([]byte("incentive/ClaimEnd"), []byte(`"2030-01-01T00:00:00Z"`))
	old.Set([]byte("incentive/HardSupplyRewardPeriods"), []byte(
		`[{"active":true,"collateral_type":"ukava","start":"2025-06-15T15:06:40Z","end":"2030-01-01T00:00:00Z",`+
			`"rewards_per_second":[{"denom":"hard","amount":"1"}]}]`))

	evmParams := app.evmKeeper.GetParams(ctx)
	first := evm.EIP712AllowedMsg{MsgTypeUrl: "/cosmos.bank.v1beta1.MsgSend"}
	last := evm.EIP712AllowedMsg{MsgTypeUrl: "/kava.liquid.v1beta1.MsgBurnDerivative"}
	evmParams.EIP712AllowedMsgs = []evm.EIP712AllowedMsg{first}
	for _, url := range retiredSigningURLs() {
		evmParams.EIP712AllowedMsgs = append(evmParams.EIP712AllowedMsgs, evm.EIP712AllowedMsg{MsgTypeUrl: url})
	}
	evmParams.EIP712AllowedMsgs = append(evmParams.EIP712AllowedMsgs, last)
	require.NoError(t, app.evmKeeper.SetParams(ctx, evmParams))
	versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
	versions[incentive.ModuleName], versions[savings.ModuleName] = 1, 1
	old.Set([]byte("savings/SupportedDenoms"), []byte(`["ukava","bkava"]`))
	versions[community.ModuleName], versions[kavadist.ModuleName], versions[committee.ModuleName] = 2, 1, 1
	app.upgradeKeeper.SetModuleVersionMap(ctx, versions)

	// A passing v1 proposal is waiting for the very next BeginBlock.
	voter := sdk.AccAddress("a committee member!!")
	const key = "Active"
	grant := &committee.ParamsChangePermission{AllowedParamsChanges: committee.AllowedParamsChanges{
		{Subspace: kavadist.ModuleName, Key: key},
		{Subspace: "auction", Key: key},
		{Subspace: kavadist.ModuleName, Key: "Periods"},
		{Subspace: incentive.ModuleName, Key: "ClaimEnd"},
		{Subspace: savings.ModuleName, Key: "SupportedDenoms"},
	}}
	retired := &committee.ParamsChangePermission{AllowedParamsChanges: grant.AllowedParamsChanges[:1]}
	com := committee.MustNewMemberCommittee(1, "test", []sdk.AccAddress{voter},
		[]committee.Permission{retired, grant, &committee.TextPermission{}}, sdk.OneDec(), time.Hour,
		committee.TALLY_OPTION_FIRST_PAST_THE_POST)
	app.committeeKeeper.SetCommittee(ctx, com)
	change := proposal.NewParameterChangeProposal("Activate", "Old parameter change", []proposal.ParamChange{
		proposal.NewParamChange(kavadist.ModuleName, key, "true"),
	})
	extend := proposal.NewParameterChangeProposal("Extend", "Extend the claim period", []proposal.ParamChange{
		proposal.NewParamChange(incentive.ModuleName, "ClaimEnd", `"2031-01-01T00:00:00Z"`),
	})
	reopen := proposal.NewParameterChangeProposal("Reopen", "Enable savings deposits", []proposal.ParamChange{
		proposal.NewParamChange(savings.ModuleName, "SupportedDenoms", `["usdx"]`),
	})
	pending := []*proposal.ParameterChangeProposal{change, extend, reopen}
	for i, content := range pending {
		id := uint64(i + 1)
		app.committeeKeeper.SetProposal(ctx, committee.MustNewProposal(content, id, com.ID, start.Add(time.Hour)))
		app.committeeKeeper.SetVote(ctx, committee.NewVote(id, voter, committee.VOTE_TYPE_YES))
	}
	require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
	app.EndBlock(abci.RequestEndBlock{Height: header.Height})
	app.Commit()

	calls := registerRehearsalUpgrade(app, plan.Name)
	header.Height++
	header.Time = start.Add(time.Second)
	check := expectRewardBlock(t, app, app.NewContext(true, header), nil)
	events := app.BeginBlock(abci.RequestBeginBlock{Header: header}).Events
	app.EndBlock(abci.RequestEndBlock{Height: header.Height})
	app.Commit()
	ctx = app.NewContext(true, header)
	require.Equal(t, 1, *calls)
	check(ctx, events)
	require.Equal(t, app.mm.GetVersionMap(), app.upgradeKeeper.GetModuleVersionMap(ctx))
	wantSigning := []evm.EIP712AllowedMsg{first, last, burnUndelegateSigning()}
	require.Equal(t, wantSigning, app.evmKeeper.GetParams(ctx).EIP712AllowedMsgs)
	require.Equal(t, vested, app.bankKeeper.GetAllBalances(ctx, owner))
	require.Equal(t, vested, app.bankKeeper.LockedCoins(ctx, owner))
	require.Empty(t, app.bankKeeper.LockedCoins(ctx.WithBlockTime(start.Add(time.Minute)), owner))
	require.Equal(t, "97ukava", app.communityKeeper.GetModuleAccountBalance(ctx).String())
	require.Equal(t, "0.250000000000000000", app.communityKeeper.GetStakingRewardsState(ctx).LastTruncationError.String())
	got, ok := app.committeeKeeper.GetCommittee(ctx, com.ID)
	require.True(t, ok)
	require.Equal(t, []committee.Permission{
		&committee.ParamsChangePermission{AllowedParamsChanges: grant.AllowedParamsChanges[1:2]},
		&committee.TextPermission{},
	}, got.GetPermissions())
	for i, content := range pending {
		_, found := app.committeeKeeper.GetProposal(ctx, uint64(i+1))
		require.False(t, found)
		handleChange := app.govKeeper.LegacyRouter().GetRoute(content.ProposalRoute())
		require.ErrorIs(t, handleChange(ctx, content), proposal.ErrUnknownSubspace)
		require.Error(t, app.committeeKeeper.ValidatePubProposal(ctx, content))
	}
	var outcomes []string
	for _, e := range events {
		if e.Type == committee.EventTypeProposalClose {
			outcome, _ := sdk.Event(e).GetAttribute(committee.AttributeKeyProposalOutcome)
			outcomes = append(outcomes, outcome.Value)
		}
	}
	require.Len(t, outcomes, len(pending))
	for _, outcome := range outcomes {
		require.Equal(t, committee.Invalid.String(), outcome)
	}
}
