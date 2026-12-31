package app

import (
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	liquid "github.com/kava-labs/kava/x/liquid/types"
)

// The SDK converts a standalone whole-token request back into shares. A prior
// exit can move that calculation across the one-ukava boundary. Keep this
// comparison separate from Liquid, which verifies positive unbonding credit.
func TestBKAVARepairExitOrder(t *testing.T) {
	for _, prior := range []bool{false, true} {
		t.Run(fmt.Sprintf("prior-wallet-exit-%v", prior), func(t *testing.T) {
			control := runExitOrder(t, prior, false)
			candidate := runExitOrder(t, prior, true)
			require.Equal(t, control, candidate, "signed inputs")
		})
	}
}

type exitOrderFixture struct {
	header                  tmproto.Header
	votes                   []abci.VoteInfo
	validator               sdk.ValAddress
	operator, first, holder protocolUser
	plan                    upgrade.Plan
	wallet                  sdk.Coin
	signed                  map[string][32]byte
}

func runExitOrder(t *testing.T, prior, repair bool) map[string][32]byte {
	t.Helper()
	t.Logf("repair=%t", repair)
	genesis := internalTestnetGenesis(t)
	cfg := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, cfg)
	user := func(name string) protocolUser {
		key := secp256k1.GenPrivKeyFromSecret([]byte("local coverage fixture " + name))
		return protocolUser{
			key: key, addr: sdk.AccAddress(key.PubKey().Address()), txConfig: cfg.TxConfig, fee: ukava(100_000),
		}
	}

	f := exitOrderFixture{
		operator: user("operator"), first: user("prior"), holder: user("recipient"),
		plan: upgrade.Plan{Name: "local-coverage"}, signed: map[string][32]byte{},
	}
	f.validator = sdk.ValAddress(f.operator.addr)
	withApp(func(app *App) {
		f.header, f.votes = initInternalTestnet(t, app, genesis)
		f.setup(t, app)
	})
	withApp(func(app *App) { f.upgradeAndBurn(t, app, prior, repair) })
	expected := int64(1)
	if repair && prior {
		expected = 0
	}
	var maturity time.Time
	withApp(func(app *App) { maturity = f.undelegate(t, app, expected) })
	for _, offset := range []time.Duration{-time.Second, 0, time.Second} {
		withApp(func(a *App) {
			registerRehearsalUpgrade(a, f.plan.Name)
			f.header.Time = maturity.Add(offset - 6*time.Second)
			nextProtocolBlock(t, a, &f.header, f.votes)
			c := f.commit(t, a)
			_, has := a.stakingKeeper.GetUnbondingDelegation(c, f.holder.addr, f.validator)
			require.Equal(t, offset < 0, has)
			paid := int64(0)
			if offset >= 0 {
				paid = expected
			}
			balance := a.bankKeeper.GetBalance(c, f.holder.addr, "ukava")
			require.Equal(t, ukava(800_000+paid), balance)
			if prior {
				require.Equal(t, ukava(900_002), a.bankKeeper.GetBalance(c, f.first.addr, "ukava"))
			}
			t.Logf("offset=%s holder=%s", offset, balance)
		})
	}
	return f.signed
}

func (f *exitOrderFixture) deliver(t *testing.T, a *App, c sdk.Context, u protocolUser, action string, msg sdk.Msg) {
	t.Helper()
	tx := u.signedTx(t, a, c, msg)
	f.signed[action] = sha256.Sum256(tx)
	r := a.DeliverTx(abci.RequestDeliverTx{Tx: tx})
	require.Zero(t, r.Code, r.Log)
	t.Logf("signed %s %x gas=%d", action, f.signed[action], r.GasUsed)
}

func (f *exitOrderFixture) commit(t *testing.T, a *App) sdk.Context {
	t.Helper()
	a.EndBlock(abci.RequestEndBlock{Height: f.header.Height})
	commit := a.Commit()
	c := a.NewContext(true, f.header)
	checkRepairInvariants(t, a, c)
	t.Logf("commit %d %X", f.header.Height, commit.Data)
	return c
}

// Six bKAVA units against five shares, after a 0.01% slash.
func (f *exitOrderFixture) setup(t *testing.T, a *App) {
	t.Helper()
	c := nextProtocolBlock(t, a, &f.header, f.votes)
	funds := TestApp{App: *a}
	require.NoError(t, funds.FundAccount(c, f.operator.addr, sdk.NewCoins(ukava(20_000_000))))
	pub := ed25519.GenPrivKeyFromSecret([]byte("local coverage fixture validator")).PubKey()
	msg, err := staking.NewMsgCreateValidator(f.validator, pub, ukava(14_999_995),
		staking.Description{Moniker: "fixture"},
		staking.NewCommissionRates(sdk.ZeroDec(), sdk.ZeroDec(), sdk.ZeroDec()), sdk.NewInt(1_000_000))
	require.NoError(t, err)
	f.deliver(t, a, c, f.operator, "validator", msg)
	v, ok := a.stakingKeeper.GetValidator(c, f.validator)
	require.True(t, ok)
	seedLiquidDelegation(t, a, c, v, 5)
	denom := a.liquidKeeper.GetLiquidStakingTokenDenom(f.validator)
	saved := sdk.NewInt64Coin(denom, 4)
	f.wallet = sdk.NewInt64Coin(denom, 2)
	require.NoError(t, funds.FundAccount(c, f.first.addr, sdk.NewCoins(ukava(1_000_000), saved)))
	require.NoError(t, funds.FundAccount(c, f.holder.addr, sdk.NewCoins(ukava(1_000_000), f.wallet)))
	seedEarnVaults(t, a, c, f.first.addr, sdk.NewCoins(saved), nil)
	require.NoError(t, funds.FundModuleAccount(c, liquid.ModuleName, sdk.NewCoins(ukava(1))))
	f.commit(t, a)
	c = nextProtocolBlock(t, a, &f.header, f.votes)
	v, ok = a.stakingKeeper.GetValidator(c, f.validator)
	require.True(t, ok && v.IsBonded())
	cons, err := v.GetConsAddr()
	require.NoError(t, err)
	a.stakingKeeper.Slash(c, cons, f.header.Height, 15, sdk.MustNewDecFromStr("0.0001"))
	v, ok = a.stakingKeeper.GetValidator(c, f.validator)
	require.True(t, ok)
	require.Equal(t, sdk.NewInt(14_998_500), v.Tokens)
	require.Equal(t, sdk.NewDec(15_000_000), v.DelegatorShares)
	f.plan.Height = f.header.Height + 1
	require.NoError(t, a.upgradeKeeper.ScheduleUpgrade(c, f.plan))
	f.commit(t, a)
}

func (f *exitOrderFixture) upgradeAndBurn(t *testing.T, a *App, prior, repair bool) {
	t.Helper()
	if repair {
		registerFundedUpgrade(a, f.plan.Name, liquidRewardFunding{
			chainID: f.header.ChainID, height: f.plan.Height - 1, balanceUKava: 1, rewardsUKava: 1,
		})
	} else {
		// The control runs the same migrations without repairing the shortfall.
		a.upgradeKeeper.SetUpgradeHandler(f.plan.Name, func(
			ctx sdk.Context, _ upgrade.Plan, from module.VersionMap,
		) (module.VersionMap, error) {
			return a.migrateV029(ctx, from)
		})
	}
	c := nextProtocolBlock(t, a, &f.header, f.votes)
	require.Equal(t, f.plan.Height, a.upgradeKeeper.GetDoneHeight(c, f.plan.Name))
	steps, cost, err := a.liquidKeeper.PlanBackingRepair(c)
	require.NoError(t, err)
	if repair {
		require.Empty(t, steps)
		require.True(t, cost.IsZero())
	} else {
		require.Len(t, steps, 1)
		require.Equal(t, sdk.OneInt(), cost)
	}
	f.commit(t, a)
	c = nextProtocolBlock(t, a, &f.header, f.votes)
	require.Equal(t, sdk.NewInt64Coin(f.wallet.Denom, 4), a.bankKeeper.GetBalance(c, f.first.addr, f.wallet.Denom))
	if prior {
		exit := liquid.NewMsgBurnUndelegate(f.first.addr, f.validator, sdk.NewInt64Coin(f.wallet.Denom, 3))
		f.deliver(t, a, c, f.first, "wallet", &exit)
		u, ok := a.stakingKeeper.GetUnbondingDelegation(c, f.first.addr, f.validator)
		require.True(t, ok)
		require.Len(t, u.Entries, 1)
		require.Equal(t, sdk.NewInt(2), u.Entries[0].Balance)
		require.Equal(t, sdk.NewInt64Coin(f.wallet.Denom, 1), a.bankKeeper.GetBalance(c, f.first.addr, f.wallet.Denom))
	}
	f.commit(t, a)
	c = nextProtocolBlock(t, a, &f.header, f.votes)
	// Preview the guarded wallet exit at exactly the same rate. Unbonding
	// the two restored shares credits one ukava even when the separate
	// one-ukava SDK request below will credit zero.
	exit := liquid.NewMsgBurnUndelegate(f.holder.addr, f.validator, f.wallet)
	_, result, err := a.Simulate(f.holder.signedTx(t, a, c, &exit))
	require.NoError(t, err)
	require.Len(t, result.MsgResponses, 1)
	var receipt liquid.MsgBurnUndelegateResponse
	require.NoError(t, receipt.Unmarshal(result.MsgResponses[0].Value))
	require.Equal(t, ukava(1), receipt.UnbondingAmount)
	require.Equal(t, f.wallet, a.bankKeeper.GetBalance(c, f.holder.addr, f.wallet.Denom))

	burn := liquid.NewMsgBurnDerivative(f.holder.addr, f.validator, f.wallet)
	f.deliver(t, a, c, f.holder, "burn", &burn)
	d, ok := a.stakingKeeper.GetDelegation(c, f.holder.addr, f.validator)
	require.True(t, ok)
	require.Equal(t, sdk.NewDec(2), d.Shares)
	f.commit(t, a)
}

func (f *exitOrderFixture) undelegate(t *testing.T, a *App, expected int64) time.Time {
	t.Helper()
	registerRehearsalUpgrade(a, f.plan.Name)
	c := nextProtocolBlock(t, a, &f.header, f.votes)
	v, ok := a.stakingKeeper.GetValidator(c, f.validator)
	require.True(t, ok)
	debit, err := a.stakingKeeper.ValidateUnbondAmount(c, f.holder.addr, f.validator, sdk.OneInt())
	require.NoError(t, err)
	require.Equal(t, sdk.OneInt(), v.TokensFromShares(sdk.NewDec(2)).TruncateInt())
	f.deliver(t, a, c, f.holder, "standalone", staking.NewMsgUndelegate(f.holder.addr, f.validator, ukava(1)))
	u, ok := a.stakingKeeper.GetUnbondingDelegation(c, f.holder.addr, f.validator)
	require.True(t, ok)
	require.Len(t, u.Entries, 1)
	maturity := c.BlockTime().Add(a.stakingKeeper.UnbondingTime(c))
	require.Equal(t, maturity, u.Entries[0].CompletionTime)
	d, ok := a.stakingKeeper.GetDelegation(c, f.holder.addr, f.validator)
	require.True(t, ok)
	require.Equal(t, sdk.NewDec(2).Sub(debit), d.Shares)
	after, ok := a.stakingKeeper.GetValidator(c, f.validator)
	require.True(t, ok)
	require.True(t, after.TokensFromShares(d.Shares).TruncateInt().IsZero())
	// In the last case the SDK values the debit at 0.999999999999999999 ukava.
	value := sdk.OneDec()
	if expected == 0 {
		value = value.Sub(sdk.SmallestDec())
	}
	require.Equal(t, value, v.TokensFromShares(debit))
	require.Equal(t, sdk.NewInt(expected), u.Entries[0].Balance)
	f.commit(t, a)
	return maturity
}
