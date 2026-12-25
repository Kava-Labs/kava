package app

import (
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	router "github.com/kava-labs/kava/x/router/types"
)

// A wallet holder can undelegate independently after a burn. Isolate that
// second step using ordinary stake, without Liquid, Earn or Router.
func TestStakingUndelegateRoundsToZero(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		v, found := app.stakingKeeper.GetValidatorByConsAddr(ctx, header.ProposerAddress)
		require.True(t, found)
		val := v.GetOperator()
		key := secp256k1.GenPrivKeyFromSecret([]byte("delegator"))
		u := protocolUser{
			key: key, addr: sdk.AccAddress(key.PubKey().Address()),
			txConfig: config.TxConfig, fee: ukava(100_000),
		}
		require.NoError(t, (TestApp{App: *app}).FundAccount(ctx, u.addr, sdk.NewCoins(ukava(2_000_000))))
		u.deliver(t, app, ctx, staking.NewMsgDelegate(u.addr, val, ukava(1_000_000)))
		power := app.stakingKeeper.TokensToConsensusPower(ctx, v.Tokens.AddRaw(1_000_000))
		app.stakingKeeper.Slash(ctx, header.ProposerAddress, header.Height, power, sdk.MustNewDecFromStr("0.0625"))

		// At 15 tokens per 16 shares, staking truncates 16/15 shares at
		// 18 decimal places. Converting back falls just below one token.
		before, found := app.stakingKeeper.GetDelegation(ctx, u.addr, val)
		require.True(t, found)
		v, found = app.stakingKeeper.GetValidator(ctx, val)
		require.True(t, found)
		debit := sdk.MustNewDecFromStr("1.066666666666666666")
		require.Equal(t, "0.999999999999999999", v.TokensFromShares(debit).String())
		bank := app.bankKeeper.GetBalance(ctx, u.addr, "ukava")
		u.deliver(t, app, ctx, staking.NewMsgUndelegate(u.addr, val, ukava(1)))
		after, found := app.stakingKeeper.GetDelegation(ctx, u.addr, val)
		require.True(t, found)
		require.Equal(t, before.Shares.Sub(debit), after.Shares)
		ubd, found := app.stakingKeeper.GetUnbondingDelegation(ctx, u.addr, val)
		require.True(t, found)
		require.Len(t, ubd.Entries, 1)
		require.True(t, ubd.Entries[0].Balance.IsZero())

		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		header.Time = ubd.Entries[0].CompletionTime
		nextProtocolBlock(t, app, &header, votes)
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		ctx = app.NewContext(true, header)
		_, found = app.stakingKeeper.GetUnbondingDelegation(ctx, u.addr, val)
		require.False(t, found)
		require.Equal(t, bank.Sub(u.fee), app.bankKeeper.GetBalance(ctx, u.addr, "ukava"))
	})
}

// The grantee pays fees. Only the owner receives stake, rewards and the
// eventual unbonding payment. A late staking failure must undo both exits.
func TestBKAVAAuthzUnbonding(t *testing.T) {
	run := func(t *testing.T, wallet bool) {
		genesis := internalTestnetGenesis(t)
		config := MakeEncodingConfig()
		withApp := newProtocolAppRunner(t, genesis.ChainID, config)
		var header tmproto.Header
		var votes []abci.VoteInfo
		var f bkavaFixture
		var entry staking.UnbondingDelegationEntry
		var balance sdk.Coin
		want := bkavaPosition{wallet: 5, savings: 4, earn: 8, delegated: 1, unbonding: 2}
		withApp(func(app *App) {
			header, votes = initInternalTestnet(t, app, genesis)
			ctx := nextProtocolBlock(t, app, &header, votes)
			f = seedBKAVA(t, app, ctx, config.TxConfig)
			alice := f.alice
			val := alice.validator
			bob := protocolUser{
				key: secp256k1.GenPrivKeyFromSecret([]byte("Bob")), addr: f.bob,
				txConfig: config.TxConfig, fee: alice.fee,
			}
			params := app.stakingKeeper.GetParams(ctx)
			params.MaxEntries = 2
			require.NoError(t, app.stakingKeeper.SetParams(ctx, params))

			// Both Alice and Liquid should accrue rewards before the exit.
			burn := liquid.NewMsgBurnDerivative(alice.addr, val, f.coin(1))
			var exit sdk.Msg = router.NewMsgWithdrawBurnUndelegate(alice.addr, val, ukava(2_000_000))
			if wallet {
				// A grant for the original burn must never authorize unbonding.
				stakeOnly, err := authz.NewMsgGrant(alice.addr, bob.addr, authz.NewGenericAuthorization(sdk.MsgTypeURL(&burn)), nil)
				require.NoError(t, err)
				alice.deliver(t, app, ctx, stakeOnly)
				unbond := liquid.NewMsgBurnUndelegate(alice.addr, val, f.coin(2))
				exit = &unbond
				denied := authz.NewMsgExec(bob.addr, []sdk.Msg{exit})
				res := bob.tryDeliver(t, app, ctx, &denied)
				require.Equal(t, authz.ErrNoAuthorizationFound.Codespace(), res.Codespace, res.Log)
				require.Equal(t, authz.ErrNoAuthorizationFound.ABCICode(), res.Code, res.Log)
				f.check(t, app, ctx, bkavaPosition{wallet: 6, savings: 4, earn: 10})
				want.wallet, want.earn = 3, 10
			}
			grant, err := authz.NewMsgGrant(alice.addr, bob.addr, authz.NewGenericAuthorization(sdk.MsgTypeURL(exit)), nil)
			require.NoError(t, err)
			alice.deliver(t, app, ctx, &burn, grant)
			app.EndBlock(abci.RequestEndBlock{Height: header.Height})
			app.Commit()
			ctx = nextProtocolBlock(t, app, &header, votes)

			// Compare hook payouts to explicit withdrawals on a discarded copy.
			backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
			reference, _ := ctx.CacheContext()
			for _, addr := range []sdk.AccAddress{backer, alice.addr} {
				rewards, err := app.distrKeeper.WithdrawDelegationRewards(reference, addr, val)
				require.NoError(t, err)
				require.True(t, rewards.AmountOf("ukava").IsPositive())
			}
			exec := authz.NewMsgExec(bob.addr, []sdk.Msg{exit})
			res := bob.tryDeliver(t, app, ctx, &exec)
			require.Zero(t, res.Code, res.Log)
			var payouts []string
			for _, event := range res.Events {
				if wallet {
					require.NotEqual(t, earn.EventTypeVaultWithdraw, event.Type)
				}
				if event.Type == staking.EventTypeUnbond {
					attr, found := sdk.Event(event).GetAttribute(router.AttributeKeyUnbondingAmount)
					require.True(t, found)
					payouts = append(payouts, attr.Value)
				}
			}
			require.Equal(t, []string{"2000000ukava"}, payouts)
			for _, addr := range []sdk.AccAddress{backer, alice.addr} {
				require.Equal(t, app.bankKeeper.GetBalance(reference, addr, "ukava"), app.bankKeeper.GetBalance(ctx, addr, "ukava"))
				start := app.distrKeeper.GetDelegatorStartingInfo(ctx, val, addr)
				delegation, found := app.stakingKeeper.GetDelegation(ctx, addr, val)
				require.True(t, found)
				require.Equal(t, delegation.Shares, start.Stake)
				require.EqualValues(t, header.Height, start.Height)
			}
			f.check(t, app, ctx, want)
			ubd, found := app.stakingKeeper.GetUnbondingDelegation(ctx, alice.addr, val)
			require.True(t, found)
			require.Len(t, ubd.Entries, 1)
			entry = ubd.Entries[0]
			require.NoError(t, app.stakingKeeper.PutUnbondingOnHold(ctx, entry.UnbondingId))
			app.EndBlock(abci.RequestEndBlock{Height: header.Height})
			app.Commit()

			// Permit the first message to complete, then fail on a second exit
			// in the same transaction. The earlier unbonding stays on hold.
			ctx = nextProtocolBlock(t, app, &header, votes)
			require.False(t, app.stakingKeeper.HasMaxUnbondingDelegationEntries(ctx, alice.addr, val))
			balance = app.bankKeeper.GetBalance(ctx, alice.addr, "ukava")
			bobBefore := app.bankKeeper.GetBalance(ctx, bob.addr, "ukava")
			period := app.distrKeeper.GetValidatorCurrentRewards(ctx, val)
			seq := app.accountKeeper.GetAccount(ctx, bob.addr).GetSequence()
			second := exit
			if wallet {
				// The two requests must fit the remaining three bKAVA to
				// exercise the staking limit on the second exit.
				last := liquid.NewMsgBurnUndelegate(alice.addr, val, f.coin(1))
				second = &last
			}
			batch := authz.NewMsgExec(bob.addr, []sdk.Msg{exit, second})
			result := bob.tryDeliver(t, app, ctx, &batch)
			require.Equal(t, staking.ErrMaxUnbondingDelegationEntries.Codespace(), result.Codespace, result.Log)
			require.Equal(t, staking.ErrMaxUnbondingDelegationEntries.ABCICode(), result.Code, result.Log)
			for _, event := range result.Events {
				require.NotContains(t, []string{
					earn.EventTypeVaultWithdraw, liquid.EventTypeBurnDerivative, staking.EventTypeUnbond,
				}, event.Type)
			}
			require.Equal(t, bobBefore.Sub(bob.fee), app.bankKeeper.GetBalance(ctx, bob.addr, "ukava"))
			require.Equal(t, seq+1, app.accountKeeper.GetAccount(ctx, bob.addr).GetSequence())
			require.Equal(t, balance, app.bankKeeper.GetBalance(ctx, alice.addr, "ukava"))
			require.Equal(t, period, app.distrKeeper.GetValidatorCurrentRewards(ctx, val))
			f.check(t, app, ctx, want)
			app.EndBlock(abci.RequestEndBlock{Height: header.Height})
			app.Commit()
		})

		withApp(func(app *App) {
			header.Time = entry.CompletionTime.Add(time.Second)
			ctx := nextProtocolBlock(t, app, &header, votes)
			f.check(t, app, ctx, want)
			app.EndBlock(abci.RequestEndBlock{Height: header.Height})
			app.Commit()
			ctx = nextProtocolBlock(t, app, &header, votes)
			require.Equal(t, balance, app.bankKeeper.GetBalance(ctx, f.alice.addr, "ukava"))
			require.NoError(t, app.stakingKeeper.UnbondingCanComplete(ctx, entry.UnbondingId))
			require.Equal(t, balance.Add(ukava(2_000_000)), app.bankKeeper.GetBalance(ctx, f.alice.addr, "ukava"))
			require.Error(t, app.stakingKeeper.UnbondingCanComplete(ctx, entry.UnbondingId))
			require.Equal(t, balance.Add(ukava(2_000_000)), app.bankKeeper.GetBalance(ctx, f.alice.addr, "ukava"))
			_, found := app.stakingKeeper.GetUnbondingDelegation(ctx, f.alice.addr, f.alice.validator)
			require.False(t, found)
			rewards, err := app.distrKeeper.WithdrawDelegationRewards(ctx, f.alice.addr, f.alice.validator)
			require.NoError(t, err)
			require.True(t, rewards.AmountOf("ukava").IsPositive())
		})
	}

	t.Run("earn", func(t *testing.T) { run(t, false) })
	t.Run("wallet", func(t *testing.T) { run(t, true) })
}
