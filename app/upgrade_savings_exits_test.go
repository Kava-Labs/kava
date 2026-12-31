package app

import (
	"testing"
	"time"

	errorsmod "cosmossdk.io/errors"
	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
)

type creditedWallet struct {
	bkavaFixture
	run           func(func(*App))
	header        tmproto.Header
	votes         []abci.VoteInfo
	funding       liquidRewardFunding
	upgradeHeight int64
}

// Alice holds 6 bKAVA (3 locked) and receives 4 from direct Savings and
// 10 from Earn. Max can spend 17. Her prior stake must survive both routes.
func newCreditedWallet(t *testing.T, afterRestart bool) *creditedWallet {
	t.Helper()
	g := internalTestnetGenesis(t)
	cfg := MakeEncodingConfig()
	w := &creditedWallet{run: newProtocolAppRunner(t, g.ChainID, cfg)}
	w.run(func(app *App) {
		w.header, w.votes = initInternalTestnet(t, app, g)
		ctx := nextProtocolBlock(t, app, &w.header, w.votes)
		// The synthetic deposit bypasses the usual creation of the Earn account.
		require.NotNil(t, app.accountKeeper.GetModuleAccount(ctx, earn.ModuleName))
		// Repair must supply one missing KAVA of backing before the first exit.
		w.bkavaFixture = seedBKAVAWithBacking(t, app, ctx, cfg.TxConfig, 24_000_000)
		funds := TestApp{App: *app}
		require.NoError(t, funds.FundModuleAccount(ctx, liquid.ModuleName, sdk.NewCoins(ukava(1_000_000))))
		w.funding = repairFunding(ctx, 1_000_000)

		alice := w.alice
		account := app.accountKeeper.GetAccount(ctx, alice.addr)
		base := auth.NewBaseAccount(alice.addr, account.GetPubKey(), account.GetAccountNumber(), account.GetSequence())
		locked := sdk.NewCoins(ukava(600_000), w.coin(3))
		periods := vesting.Periods{{Length: 3600, Amount: locked}}
		app.accountKeeper.SetAccount(ctx, vesting.NewPeriodicVestingAccount(base, locked, ctx.BlockTime().Unix(), periods))
		alice.deliver(t, app, ctx, staking.NewMsgDelegate(alice.addr, alice.validator, ukava(200_000)))
		w.upgradeHeight = w.header.Height + 1
		plan := upgrade.Plan{Name: t.Name(), Height: w.upgradeHeight}
		require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
		app.EndBlock(abci.RequestEndBlock{Height: w.header.Height})
		app.Commit()
	})
	if afterRestart {
		w.block(t, nil)
	}
	return w
}

// Each block opens the previous commit in a fresh application.
func (w *creditedWallet) block(t *testing.T, deliver func(*App, sdk.Context)) {
	t.Helper()
	w.run(func(app *App) {
		app.upgradeKeeper.SetUpgradeHandler(t.Name(), savingsUpgradeHandler(app, nil, w.funding))
		ctx := nextProtocolBlock(t, app, &w.header, w.votes)
		require.Equal(t, w.upgradeHeight, app.upgradeKeeper.GetDoneHeight(ctx, t.Name()))
		if deliver != nil {
			deliver(app, ctx)
		}
		app.EndBlock(abci.RequestEndBlock{Height: w.header.Height})
		app.Commit()
		ctx = app.NewContext(true, w.header)
		checkRepairInvariants(t, app, ctx)
		checkSavingsInvariants(t, app, ctx)
	})
}

func TestV029SavingsWalletExits(t *testing.T) {
	for _, tc := range []struct {
		name         string
		afterRestart bool
		amounts      []int64
	}{
		{"upgrade-block", false, []int64{17}},
		{"after-restart", true, []int64{17}},
		{"split", true, []int64{6, 11}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, route := range []string{"stake", "unbond"} {
				t.Run(route, func(t *testing.T) {
					w := newCreditedWallet(t, tc.afterRestart)
					w.checkExit(t, tc.amounts, route == "unbond")
				})
			}
		})
	}
}

func (w *creditedWallet) checkExit(t *testing.T, amounts []int64, unbond bool) {
	t.Helper()
	alice := w.alice
	var maturity time.Time
	var beforePayment sdk.Coin
	wantStake := sdk.NewDec(17_200_000)
	if unbond {
		wantStake = sdk.NewDec(200_000)
	}
	w.block(t, func(app *App, ctx sdk.Context) {
		bk, sk := app.bankKeeper, app.stakingKeeper
		maturity = ctx.BlockTime().Add(sk.UnbondingTime(ctx))
		bonded := sk.GetBondedPool(ctx).GetAddress()
		notBonded := sk.GetNotBondedPool(ctx).GetAddress()
		wantBonded := bk.GetBalance(ctx, bonded, "ukava")
		wantNotBonded := bk.GetBalance(ctx, notBonded, "ukava")
		before, ok := sk.GetValidator(ctx, alice.validator)
		require.True(t, ok)
		beforePayment = w.redeem(t, app, ctx, amounts, unbond, maturity)
		after, ok := sk.GetValidator(ctx, alice.validator)
		require.True(t, ok)
		pending, found := sk.GetUnbondingDelegation(ctx, alice.addr, alice.validator)
		require.Equal(t, unbond, found)
		if unbond {
			wantBonded = wantBonded.Sub(ukava(17_000_000))
			wantNotBonded = wantNotBonded.Add(ukava(17_000_000))
			require.Equal(t, before.Tokens.SubRaw(17_000_000), after.Tokens)
			require.Equal(t, before.DelegatorShares.Sub(sdk.NewDec(17_000_000)), after.DelegatorShares)
			// Requests in the same block merge into one entry.
			require.Len(t, pending.Entries, 1)
			require.Equal(t, sdk.NewInt(17_000_000), pending.Entries[0].Balance)
			require.Equal(t, maturity, pending.Entries[0].CompletionTime)
		} else {
			require.Equal(t, before, after)
		}
		require.Equal(t, wantBonded, bk.GetBalance(ctx, bonded, "ukava"))
		require.Equal(t, wantNotBonded, bk.GetBalance(ctx, notBonded, "ukava"))
		d, ok := sk.GetDelegation(ctx, alice.addr, alice.validator)
		require.True(t, ok)
		require.Equal(t, wantStake, d.Shares)
		acc := app.accountKeeper.GetAccount(ctx, alice.addr).(*vesting.PeriodicVestingAccount)
		require.Equal(t, sdk.NewCoins(ukava(600_000)), acc.DelegatedVesting)
		require.Equal(t, sdk.NewCoins(ukava(16_600_000)), acc.DelegatedFree)
		require.Equal(t, sdk.NewCoins(w.coin(3)), bk.LockedCoins(ctx, alice.addr))
	})

	w.checkMaturity(t, maturity, unbond, beforePayment, wantStake)
}

func (w *creditedWallet) redeem(
	t *testing.T, app *App, ctx sdk.Context, amounts []int64, unbond bool, maturity time.Time,
) sdk.Coin {
	t.Helper()
	alice, bk, sk := w.alice, app.bankKeeper, app.stakingKeeper
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleName)
	require.Equal(t, w.coin(20), bk.GetBalance(ctx, alice.addr, w.denom))
	require.Equal(t, w.coin(17), bk.SpendableCoin(ctx, alice.addr, w.denom))
	require.Equal(t, w.coin(5), bk.GetBalance(ctx, w.bob, w.denom))

	// Compare the reward hooks to explicit withdrawals on a discarded copy.
	// Repair starts a new Liquid reward period in the upgrade block.
	ref, _ := ctx.CacheContext()
	for _, addr := range []sdk.AccAddress{backer, alice.addr} {
		rewards, err := app.distrKeeper.WithdrawDelegationRewards(ref, addr, alice.validator)
		require.NoError(t, err)
		require.Equal(t, !addr.Equals(backer) || ctx.BlockHeight() > w.upgradeHeight, rewards.AmountOf("ukava").IsPositive())
	}
	beforePayment := bk.GetBalance(ref, alice.addr, "ukava")
	wantBacker := bk.GetBalance(ref, backer, "ukava")
	var spent int64
	for _, n := range amounts {
		burn := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, w.coin(n))
		var msg sdk.Msg = &burn
		if unbond {
			exit := liquid.NewMsgBurnUndelegate(alice.addr, alice.validator, w.coin(n))
			msg = &exit
		}
		res := alice.tryDeliver(t, app, ctx, msg)
		require.Zero(t, res.Code, res.Log)
		beforePayment = beforePayment.Sub(alice.fee)
		require.Equal(t, beforePayment, bk.GetBalance(ctx, alice.addr, "ukava"))
		require.Equal(t, wantBacker, bk.GetBalance(ctx, backer, "ukava"))
		spent += n
		require.Equal(t, w.coin(20-spent), bk.GetBalance(ctx, alice.addr, w.denom))
		require.Equal(t, w.coin(25-spent), bk.GetSupply(ctx, w.denom))
		d, found := sk.GetDelegation(ctx, backer, alice.validator)
		require.True(t, found)
		require.Equal(t, sdk.NewDec((25-spent)*1_000_000), d.Shares)
		w.checkReceipt(t, res, msg, w.coin(n), maturity)
		require.Equal(t, w.coin(5), bk.GetBalance(ctx, w.bob, w.denom))
	}
	return beforePayment
}

func (w *creditedWallet) checkMaturity(
	t *testing.T, maturity time.Time, unbond bool, beforePayment sdk.Coin, wantStake sdkmath.LegacyDec,
) {
	t.Helper()
	alice := w.alice

	// nextProtocolBlock advances time by six seconds. Check the last second
	// before maturity, the exact deadline and the first block after payment.
	for _, offset := range []time.Duration{-time.Second, 0, time.Second} {
		w.header.Time = maturity.Add(offset - 6*time.Second)
		w.block(t, nil)
		require.Equal(t, maturity.Add(offset), w.header.Time)
		w.run(func(app *App) {
			ctx := app.NewContext(true, w.header)
			stake, found := app.stakingKeeper.GetDelegation(ctx, alice.addr, alice.validator)
			require.True(t, found)
			require.Equal(t, wantStake, stake.Shares)
			_, pending := app.stakingKeeper.GetUnbondingDelegation(ctx, alice.addr, alice.validator)
			require.Equal(t, unbond && offset < 0, pending)
			want := beforePayment
			if unbond && offset >= 0 {
				want = want.Add(ukava(17_000_000))
			}
			require.Equal(t, want, app.bankKeeper.GetBalance(ctx, alice.addr, "ukava"))
			require.Equal(t, w.coin(3), app.bankKeeper.GetBalance(ctx, alice.addr, w.denom))
		})
	}
}

func (w *creditedWallet) checkReceipt(
	t *testing.T, res abci.ResponseDeliverTx, msg sdk.Msg, amount sdk.Coin, maturity time.Time,
) {
	t.Helper()
	var data sdk.TxMsgData
	require.NoError(t, data.Unmarshal(res.Data))
	require.Len(t, data.MsgResponses, 1)
	require.Equal(t, sdk.MsgTypeURL(msg)+"Response", data.MsgResponses[0].TypeUrl)
	_, unbond := msg.(*liquid.MsgBurnUndelegate)
	tokens := sdk.NewCoin("ukava", amount.Amount)
	if unbond {
		var r liquid.MsgBurnUndelegateResponse
		require.NoError(t, r.Unmarshal(data.MsgResponses[0].Value))
		require.Equal(t, tokens, r.UnbondingAmount)
		require.Equal(t, maturity, r.CompletionTime)
	} else {
		var r liquid.MsgBurnDerivativeResponse
		require.NoError(t, r.Unmarshal(data.MsgResponses[0].Value))
		require.Equal(t, sdk.NewDecFromInt(amount.Amount), r.Received)
	}
	var burns, credits []string
	for _, ev := range res.Events {
		switch ev.Type {
		case liquid.EventTypeBurnDerivative:
			val, _ := sdk.Event(ev).GetAttribute(liquid.AttributeKeyValidator)
			require.Equal(t, w.alice.validator.String(), val.Value)
			a, _ := sdk.Event(ev).GetAttribute(sdk.AttributeKeyAmount)
			burns = append(burns, a.Value)
		case staking.EventTypeUnbond:
			a, _ := sdk.Event(ev).GetAttribute(liquid.AttributeKeyUnbondingAmount)
			credits = append(credits, a.Value)
		}
	}
	require.Equal(t, []string{amount.String()}, burns)
	if unbond {
		require.Equal(t, []string{tokens.String()}, credits)
	} else {
		require.Empty(t, credits)
	}
}

// A slash changes the token value of each share. A partial exit can leave
// a spendable remainder that cannot pay even one ukava on this validator.
func TestV029SavingsWalletGuards(t *testing.T) {
	w := newCreditedWallet(t, true)
	alice, unit := w.alice, sdk.NewInt64Coin(w.denom, 1)
	val := alice.validator
	var credit sdkmath.Int
	w.block(t, func(app *App, ctx sdk.Context) {
		bk, sk := app.bankKeeper, app.stakingKeeper
		v, ok := sk.GetValidator(ctx, val)
		require.True(t, ok)
		power := sk.TokensToConsensusPower(ctx, v.Tokens)
		sk.Slash(ctx, w.header.ProposerAddress, w.header.Height, power, sdk.MustNewDecFromStr("0.2"))
		params := sk.GetParams(ctx)
		params.MaxEntries = 1
		require.NoError(t, sk.SetParams(ctx, params))

		reject := func(msg sdk.Msg, want *errorsmod.Error) {
			t.Helper()
			before, err := readBKAVACustody(app, ctx)
			require.NoError(t, err)
			balance := bk.GetAllBalances(ctx, alice.addr)
			acc := app.accountKeeper.GetAccount(ctx, alice.addr)
			stake, _ := sk.GetDelegation(ctx, alice.addr, val)
			pending, _ := sk.GetUnbondingDelegation(ctx, alice.addr, val)
			rewards := app.distrKeeper.GetValidatorCurrentRewards(ctx, val)

			res := alice.tryDeliver(t, app, ctx, msg)
			require.Equal(t, want.Codespace(), res.Codespace, res.Log)
			require.Equal(t, want.ABCICode(), res.Code, res.Log)
			for _, event := range res.Events {
				require.NotContains(t, []string{liquid.EventTypeBurnDerivative, staking.EventTypeUnbond}, event.Type)
			}
			// Ante still charges the fee and advances the sequence.
			require.NoError(t, acc.SetSequence(acc.GetSequence()+1))
			require.Equal(t, acc, app.accountKeeper.GetAccount(ctx, alice.addr))
			require.Equal(t, balance.Sub(alice.fee), bk.GetAllBalances(ctx, alice.addr))
			after, err := readBKAVACustody(app, ctx)
			require.NoError(t, err)
			require.Equal(t, before, after)
			d, _ := sk.GetDelegation(ctx, alice.addr, val)
			require.Equal(t, stake, d)
			ubd, _ := sk.GetUnbondingDelegation(ctx, alice.addr, val)
			require.Equal(t, pending, ubd)
			require.Equal(t, rewards, app.distrKeeper.GetValidatorCurrentRewards(ctx, val))
		}
		rejectBoth := func(amount sdk.Coin, want *errorsmod.Error) {
			t.Helper()
			stake := liquid.NewMsgBurnDerivative(alice.addr, val, amount)
			unbond := liquid.NewMsgBurnUndelegate(alice.addr, val, amount)
			reject(&stake, want)
			reject(&unbond, want)
		}
		rejectBoth(w.coin(17).Add(unit), sdkerrors.ErrInsufficientFunds)
		rejectBoth(unit, liquid.ErrUntransferableShares)

		// Fill the queue. A failed second unbond must leave exactly the
		// same amount available for a stake-only retry.
		v, ok = sk.GetValidator(ctx, val)
		require.True(t, ok)
		credit = v.TokensFromShares(sdk.NewDec(5_000_000)).TruncateInt()
		require.True(t, credit.IsPositive() && credit.LT(ukava(5_000_000).Amount))
		first := liquid.NewMsgBurnUndelegate(alice.addr, val, w.coin(5))
		alice.deliver(t, app, ctx, &first)
		partial := w.coin(12).Sub(unit)
		second := liquid.NewMsgBurnUndelegate(alice.addr, val, partial)
		reject(&second, staking.ErrMaxUnbondingDelegationEntries)
		retry := liquid.NewMsgBurnDerivative(alice.addr, val, partial)
		alice.deliver(t, app, ctx, &retry)
		rejectBoth(unit, liquid.ErrUntransferableShares)
	})
	w.run(func(app *App) {
		ctx := app.NewContext(true, w.header)
		require.Equal(t, unit, app.bankKeeper.SpendableCoin(ctx, alice.addr, w.denom))
		require.Equal(t, w.coin(3).Add(unit), app.bankKeeper.GetBalance(ctx, alice.addr, w.denom))
		d, ok := app.stakingKeeper.GetDelegation(ctx, alice.addr, val)
		require.True(t, ok)
		require.Equal(t, sdk.NewDec(12_199_999), d.Shares)
		ubd, ok := app.stakingKeeper.GetUnbondingDelegation(ctx, alice.addr, val)
		require.True(t, ok)
		require.Len(t, ubd.Entries, 1)
		require.Equal(t, credit, ubd.Entries[0].Balance)
	})
}
