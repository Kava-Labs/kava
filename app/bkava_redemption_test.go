package app

import (
	"strings"
	"testing"
	"time"

	errorsmod "cosmossdk.io/errors"
	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	router "github.com/kava-labs/kava/x/router/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

func TestBKAVAFractionalWithdrawal(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	var header tmproto.Header
	var votes []abci.VoteInfo
	var f bkavaFixture
	var expected bkavaInventory
	var balance sdk.Coin
	var wallet sdk.Coin
	var validator sdk.ValAddress
	check := func(app *App, ctx sdk.Context) {
		t.Helper()
		after, err := readBKAVACustody(app, ctx)
		require.NoError(t, err)
		require.Equal(t, expected, after)
		require.Equal(t, balance, app.bankKeeper.GetBalance(ctx, f.alice.addr, f.denom))
		require.Equal(t, wallet, app.bankKeeper.GetBalance(ctx, f.alice.addr, wallet.Denom))
		_, found := app.stakingKeeper.GetDelegation(ctx, f.alice.addr, validator)
		require.False(t, found)
		msg, broken := stakingkeeper.AllInvariants(app.stakingKeeper)(ctx)
		require.False(t, broken, msg)
	}
	withApp(func(app *App) {
		header, votes = initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f = seedBKAVA(t, app, ctx, config.TxConfig)
		alice := f.alice
		// One share out of ten million against fifteen million assets quotes
		// one unit. Alice can withdraw it and keep her fractional shares.
		app.earnKeeper.SetVaultRecord(ctx, earn.NewVaultRecord(f.denom, sdk.NewDec(10_000_000)))
		for i, owner := range []sdk.AccAddress{alice.addr, f.bob} {
			shares := earn.NewVaultShares(earn.NewVaultShare(f.denom, sdk.NewDec([]int64{1, 9_999_999}[i])))
			app.earnKeeper.SetVaultShareRecord(ctx, earn.NewVaultShareRecord(owner, shares))
		}
		quoted, err := app.earnKeeper.GetVaultAccountValue(ctx, f.denom, alice.addr)
		require.NoError(t, err)
		require.Equal(t, sdk.NewInt64Coin(f.denom, 1), quoted)

		// A separate, fully backed wallet position after a 20% slash.
		v := votes[1].Validator
		app.stakingKeeper.Slash(ctx, v.Address, header.Height, v.Power, sdk.MustNewDecFromStr("0.2"))
		val, found := app.stakingKeeper.GetValidatorByConsAddr(ctx, v.Address)
		require.True(t, found)
		validator = val.GetOperator()
		seedLiquidDelegation(t, app, ctx, val, 3)
		wallet = sdk.NewInt64Coin(app.liquidKeeper.GetLiquidStakingTokenDenom(validator), 3)
		require.NoError(t, TestApp{App: *app}.FundAccount(ctx, alice.addr, sdk.NewCoins(wallet)))
		balance = f.coin(6)
		expected, err = readBKAVACustody(app, ctx)
		require.NoError(t, err)

		reject := func(msg sdk.Msg, want *errorsmod.Error) {
			t.Helper()
			before := app.bankKeeper.GetBalance(ctx, alice.addr, "ukava")
			seq := app.accountKeeper.GetAccount(ctx, alice.addr).GetSequence()
			res := alice.tryDeliver(t, app, ctx, msg)
			require.Equal(t, want.Codespace(), res.Codespace, res.Log)
			require.Equal(t, want.ABCICode(), res.Code, res.Log)
			require.Equal(t, before.Sub(alice.fee), app.bankKeeper.GetBalance(ctx, alice.addr, "ukava"))
			require.Equal(t, seq+1, app.accountKeeper.GetAccount(ctx, alice.addr).GetSequence())
			for _, event := range res.Events {
				require.NotContains(t, []string{
					earn.EventTypeVaultWithdraw, liquid.EventTypeBurnDerivative, staking.EventTypeUnbond,
				}, event.Type)
			}
			check(app, ctx)
		}
		overdraw := earn.NewMsgWithdraw(alice.addr.String(), quoted.Add(quoted), earn.STRATEGY_TYPE_SAVINGS)
		reject(overdraw, earn.ErrInsufficientValue)
		reject(router.NewMsgWithdrawBurn(alice.addr, alice.validator, ukava(2)), earn.ErrInsufficientValue)
		reject(router.NewMsgWithdrawBurnUndelegate(alice.addr, alice.validator, ukava(2)), earn.ErrInsufficientValue)
		burn := liquid.NewMsgBurnDerivative(alice.addr, validator, sdk.NewInt64Coin(wallet.Denom, 1))
		reject(&burn, liquid.ErrUntransferableShares)
		unbond := liquid.NewMsgBurnUndelegate(alice.addr, validator, burn.Amount)
		reject(&unbond, liquid.ErrUntransferableShares)

		alice.deliver(t, app, ctx, earn.NewMsgWithdraw(alice.addr.String(), quoted, earn.STRATEGY_TYPE_SAVINGS))
		balance = balance.Add(quoted)
		shares, found := app.earnKeeper.GetVaultAccountShares(ctx, alice.addr)
		require.True(t, found)
		require.Equal(t, sdk.MustNewDecFromStr("0.333333333333333333"), shares.AmountOf(f.denom))
		expected, err = readBKAVACustody(app, ctx)
		require.NoError(t, err)
		require.Equal(t, f.coin(15).Sub(quoted).Amount, expected.row(f.denom).earn)
		check(app, ctx)
		reject(earn.NewMsgWithdraw(alice.addr.String(), quoted, earn.STRATEGY_TYPE_SAVINGS), earn.ErrInsufficientValue)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
	})
	withApp(func(app *App) {
		check(app, nextProtocolBlock(t, app, &header, votes))
	})
}

// A preview uses the previous commit. Submit the identical bytes first in
// the next block and compare monetary events, excluding timestamps.
func (u protocolUser) simulateExit(t *testing.T, app *App, ctx sdk.Context, msg sdk.Msg) {
	t.Helper()
	tx := u.signedTx(t, app, ctx, msg)
	_, sim, err := app.Simulate(tx)
	require.NoError(t, err)
	res := app.DeliverTx(abci.RequestDeliverTx{Tx: tx})
	require.Zero(t, res.Code, res.Log)
	attributes := func(events []abci.Event, kind string) map[string]string {
		t.Helper()
		var fields map[string]string
		for _, event := range events {
			if event.Type != kind {
				continue
			}
			require.Nil(t, fields, "duplicate %s event", kind)
			fields = make(map[string]string)
			for _, attr := range event.Attributes {
				if attr.Key != staking.AttributeKeyCompletionTime {
					require.NotContains(t, fields, attr.Key, kind)
					fields[attr.Key] = attr.Value
				}
			}
		}
		return fields
	}
	check := func(kind, key, want string) {
		t.Helper()
		preview := attributes(sim.Events, kind)
		require.Equal(t, want, preview[key], kind)
		require.Equal(t, preview, attributes(res.Events, kind), kind)
	}
	denom := app.liquidKeeper.GetLiquidStakingTokenDenom(u.validator)
	check(earn.EventTypeVaultWithdraw, earn.AttributeKeyVaultDenom, denom)
	check(liquid.EventTypeBurnDerivative, liquid.AttributeKeyValidator, u.validator.String())
	if _, unbond := msg.(*router.MsgWithdrawBurnUndelegate); unbond {
		check(staking.EventTypeUnbond, staking.AttributeKeyValidator, u.validator.String())
	} else {
		require.Nil(t, attributes(sim.Events, staking.EventTypeUnbond))
		require.Nil(t, attributes(res.Events, staking.EventTypeUnbond))
	}
}

// Exhaust both validators in the same evolving state. Each holder must get
// the same entitlement whether they redeem first or last.
func TestBKAVASequentialRedemption(t *testing.T) {
	for _, tc := range []struct {
		name      string
		bobFirst  bool
		uppercase bool
	}{
		{name: "alice-first"},
		{name: "bob-first", bobFirst: true},
		{name: "bob-first-uppercase", bobFirst: true, uppercase: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			genesis := internalTestnetGenesis(t)
			config := MakeEncodingConfig()
			withApp := newProtocolAppRunner(t, genesis.ChainID, config)
			var header tmproto.Header
			var votes []abci.VoteInfo
			var users []protocolUser
			paid := make([]sdk.Coin, 0, 2)
			var first, second sdk.ValAddress
			assertEmpty := func(app *App, ctx sdk.Context) {
				t.Helper()
				inv, err := readBKAVACustody(app, ctx)
				require.NoError(t, err)
				require.Empty(t, inv.byDenom)
				msg, broken := stakingkeeper.AllInvariants(app.stakingKeeper)(ctx)
				require.False(t, broken, msg)
			}

			withApp(func(app *App) {
				header, votes = initInternalTestnet(t, app, genesis)
				ctx := nextProtocolBlock(t, app, &header, votes)
				f := seedBKAVA(t, app, ctx, config.TxConfig)
				first = f.alice.validator
				bob := protocolUser{key: secp256k1.GenPrivKeyFromSecret([]byte("Bob")), addr: f.bob,
					validator: first, txConfig: config.TxConfig, fee: f.alice.fee}
				users = []protocolUser{f.alice, bob}
				if tc.bobFirst {
					users[0], users[1] = users[1], users[0]
				}

				// The second validator has wallet-only balances at 0.8 ukava per share.
				v := votes[1].Validator
				val, found := app.stakingKeeper.GetValidatorByConsAddr(ctx, v.Address)
				require.True(t, found)
				second = val.GetOperator()
				seedLiquidDelegation(t, app, ctx, val, 10_000_000)
				pos := sdk.NewInt64Coin(app.liquidKeeper.GetLiquidStakingTokenDenom(second), 5_000_000)
				for _, user := range users {
					require.NoError(t, TestApp{App: *app}.FundAccount(ctx, user.addr, sdk.NewCoins(pos)))
				}
				power := app.stakingKeeper.TokensToConsensusPower(ctx, val.Tokens.AddRaw(10_000_000))
				app.stakingKeeper.Slash(ctx, v.Address, header.Height, power, sdk.MustNewDecFromStr("0.2"))

				for _, user := range users {
					app.EndBlock(abci.RequestEndBlock{Height: header.Height})
					app.Commit()
					ctx = nextProtocolBlock(t, app, &header, votes)
					want := ukava(5_000_000)
					if user.addr.Equals(f.bob) {
						msg := router.NewMsgWithdrawBurnUndelegate(user.addr, first, want)
						if tc.uppercase {
							msg.Validator = strings.ToUpper(msg.Validator)
						}
						user.simulateExit(t, app, ctx, msg)
					} else {
						user.simulateExit(t, app, ctx, router.NewMsgWithdrawBurn(user.addr, first, ukava(10_000_000)))
						withdraw := savings.NewMsgWithdraw(user.addr, sdk.NewCoins(f.coin(4)))
						burn := liquid.NewMsgBurnDerivative(user.addr, first, f.coin(10))
						want = ukava(20_000_000)
						user.deliver(t, app, ctx, &withdraw, &burn, staking.NewMsgUndelegate(user.addr, first, want))
					}
					burn := liquid.NewMsgBurnDerivative(user.addr, second, pos)
					user.deliver(t, app, ctx, &burn, staking.NewMsgUndelegate(user.addr, second, ukava(4_000_000)))
					for _, item := range []struct {
						validator sdk.ValAddress
						amount    sdk.Coin
					}{{first, want}, {second, ukava(4_000_000)}} {
						_, found := app.stakingKeeper.GetDelegation(ctx, user.addr, item.validator)
						require.False(t, found)
						ubd, found := app.stakingKeeper.GetUnbondingDelegation(ctx, user.addr, item.validator)
						require.True(t, found)
						require.Len(t, ubd.Entries, 1)
						require.Equal(t, item.amount.Amount, ubd.Entries[0].Balance)
					}
					paid = append(paid, app.bankKeeper.GetBalance(ctx, user.addr, "ukava").Add(want).Add(ukava(4_000_000)))
				}
				assertEmpty(app, ctx)
				duration := app.stakingKeeper.UnbondingTime(ctx)
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
				header.Time = header.Time.Add(duration + time.Second)
			})

			withApp(func(app *App) {
				nextProtocolBlock(t, app, &header, votes)
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
				ctx := app.NewContext(true, header)
				assertEmpty(app, ctx)
				for i, user := range users {
					require.Equal(t, paid[i], app.bankKeeper.GetBalance(ctx, user.addr, "ukava"))
					for _, validator := range []sdk.ValAddress{first, second} {
						_, found := app.stakingKeeper.GetUnbondingDelegation(ctx, user.addr, validator)
						require.False(t, found)
					}
				}
			})
		})
	}
}
