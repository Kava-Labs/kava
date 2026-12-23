package app

import (
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	distrkeeper "github.com/cosmos/cosmos-sdk/x/distribution/keeper"
	dist "github.com/cosmos/cosmos-sdk/x/distribution/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	liquid "github.com/kava-labs/kava/x/liquid/types"
)

// Restored shares participate in staking as usual. Check reward recipients,
// cancellation, redelegation and a slash for an infraction before the exit.
func TestBKAVARestoredStake(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	var header tmproto.Header
	var votes []abci.VoteInfo
	var alice protocolUser
	var maturity time.Time
	var balance sdk.Coin
	commit := func(app *App) {
		t.Helper()
		app.EndBlock(abci.RequestEndBlock{Height: header.Height})
		app.Commit()
		ctx := app.NewContext(true, header)
		for _, invariant := range []sdk.Invariant{
			stakingkeeper.AllInvariants(app.stakingKeeper), distrkeeper.AllInvariants(app.distrKeeper),
		} {
			check, _ := ctx.CacheContext()
			msg, broken := invariant(check)
			require.False(t, broken, msg)
		}
	}
	withApp(func(app *App) {
		header, votes = initInternalTestnet(t, app, genesis)
		ctx := nextProtocolBlock(t, app, &header, votes)
		f := seedBKAVA(t, app, ctx, config.TxConfig)
		alice = f.alice
		val, sk, bk := alice.validator, app.stakingKeeper, app.bankKeeper
		backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
		v, ok := sk.GetValidator(ctx, val)
		require.True(t, ok)
		power := sk.TokensToConsensusPower(ctx, v.Tokens)
		sk.Slash(ctx, header.ProposerAddress, header.Height, power, sdk.MustNewDecFromStr("0.2"))
		first := liquid.NewMsgBurnDerivative(alice.addr, val, sdk.NewInt64Coin(f.denom, 1_000_003))
		alice.deliver(t, app, ctx, dist.NewMsgSetWithdrawAddress(alice.addr, f.bob), &first)
		commit(app)

		ctx = nextProtocolBlock(t, app, &header, votes)
		// Compare each reward hook with a withdrawal before the second burn.
		reference, _ := ctx.CacheContext()
		for _, owner := range []sdk.AccAddress{backer, alice.addr} {
			rewards, err := app.distrKeeper.WithdrawDelegationRewards(reference, owner, val)
			require.NoError(t, err)
			require.True(t, rewards.AmountOf("ukava").IsPositive())
		}
		balance = bk.GetBalance(ctx, alice.addr, "ukava").Sub(alice.fee)
		second := liquid.NewMsgBurnDerivative(alice.addr, val, sdk.NewInt64Coin(f.denom, 3_999_997))
		alice.deliver(t, app, ctx, &second)
		require.Equal(t, balance, bk.GetBalance(ctx, alice.addr, "ukava"))
		for _, receiver := range []sdk.AccAddress{backer, f.bob} {
			require.Equal(t, bk.GetAllBalances(reference, receiver), bk.GetAllBalances(ctx, receiver))
		}
		v, ok = sk.GetValidator(ctx, val)
		require.True(t, ok)
		for _, owner := range []sdk.AccAddress{backer, alice.addr} {
			d, found := sk.GetDelegation(ctx, owner, val)
			require.True(t, found)
			start := app.distrKeeper.GetDelegatorStartingInfo(ctx, val, owner)
			require.EqualValues(t, header.Height, start.Height)
			require.Equal(t, v.TokensFromSharesTruncated(d.Shares), start.Stake)
		}
		d, found := sk.GetDelegation(ctx, alice.addr, val)
		require.True(t, found)
		require.Equal(t, sdk.NewDec(5_000_000), d.Shares)
		_, found = sk.GetUnbondingDelegation(ctx, alice.addr, val)
		require.False(t, found)
		power = sk.TokensToConsensusPower(ctx, v.Tokens)
		infraction := header.Height
		commit(app)

		ctx = nextProtocolBlock(t, app, &header, votes)
		dst, ok := sk.GetValidatorByConsAddr(ctx, votes[1].Validator.Address)
		require.True(t, ok)
		alice.deliver(t, app, ctx, staking.NewMsgUndelegate(alice.addr, val, ukava(4_000_000)))
		maturity = header.Time.Add(sk.UnbondingTime(ctx))
		alice.deliver(t, app, ctx,
			staking.NewMsgCancelUnbondingDelegation(alice.addr, val, header.Height, ukava(1_000_000)),
			staking.NewMsgBeginRedelegate(alice.addr, val, dst.GetOperator(), ukava(1_000_000)))
		balance = balance.Sub(alice.fee).Sub(alice.fee)
		require.Equal(t, balance, bk.GetBalance(ctx, alice.addr, "ukava"))
		require.True(t, sk.HasReceivingRedelegation(ctx, alice.addr, dst.GetOperator()))
		commit(app)

		ctx = nextProtocolBlock(t, app, &header, votes)
		sk.Slash(ctx, header.ProposerAddress, infraction, power, sdk.MustNewDecFromStr("0.1"))
		ubd, found := sk.GetUnbondingDelegation(ctx, alice.addr, val)
		require.True(t, found)
		require.Len(t, ubd.Entries, 1)
		require.Equal(t, maturity, ubd.Entries[0].CompletionTime)
		require.Equal(t, sdk.NewInt(2_700_000), ubd.Entries[0].Balance)
		d, found = sk.GetDelegation(ctx, alice.addr, dst.GetOperator())
		require.True(t, found)
		require.Equal(t, sdk.NewDec(900_000), d.Shares)
		commit(app)
	})
	withApp(func(app *App) {
		for _, offset := range []time.Duration{-time.Second, 0, time.Second} {
			header.Time = maturity.Add(offset - 6*time.Second)
			nextProtocolBlock(t, app, &header, votes)
			commit(app)
			ctx := app.NewContext(true, header)
			_, pending := app.stakingKeeper.GetUnbondingDelegation(ctx, alice.addr, alice.validator)
			require.Equal(t, offset < 0, pending)
			if offset == 0 {
				balance = balance.Add(ukava(2_700_000))
			}
			require.Equal(t, balance, app.bankKeeper.GetBalance(ctx, alice.addr, "ukava"))
		}
	})
}
