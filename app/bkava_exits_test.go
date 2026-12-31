package app

import (
	"testing"

	errorsmod "cosmossdk.io/errors"
	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	gov "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	router "github.com/kava-labs/kava/x/router/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

func TestExistingBKAVAExits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		slash bool
	}{
		{"unslashed", false},
		{"slashed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			genesis := internalTestnetGenesis(t)
			config := MakeEncodingConfig()
			withApp := newProtocolAppRunner(t, genesis.ChainID, config)
			var header tmproto.Header
			var votes []abci.VoteInfo
			var f bkavaFixture
			initial := bkavaPosition{wallet: 6, savings: 4, earn: 10}
			partial := bkavaPosition{savings: 1, earn: 7, delegated: 12}

			withApp(func(app *App) {
				header, votes = initInternalTestnet(t, app, genesis)
				ctx := nextProtocolBlock(t, app, &header, votes)
				f = seedBKAVA(t, app, ctx, config.TxConfig)
				f.check(t, app, ctx, initial)
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()

				ctx = nextProtocolBlock(t, app, &header, votes)
				if tc.slash {
					val, found := app.stakingKeeper.GetValidator(ctx, f.alice.validator)
					require.True(t, found)
					power := app.stakingKeeper.TokensToConsensusPower(ctx, val.Tokens)
					app.stakingKeeper.Slash(ctx, header.ProposerAddress, header.Height, power, sdk.MustNewDecFromStr("0.5"))
					f.ukavaPerBKAVA /= 2
				}
				f.check(t, app, ctx, initial)
				f.checkRejectedExits(t, app, ctx, initial)

				alice := f.alice
				withdraw := savings.NewMsgWithdraw(alice.addr, sdk.NewCoins(f.coin(3)))
				alice.deliver(t, app, ctx, &withdraw)
				f.check(t, app, ctx, bkavaPosition{wallet: 9, savings: 1, earn: 10})
				alice.deliver(t, app, ctx, earn.NewMsgWithdraw(alice.addr.String(), f.coin(3), earn.STRATEGY_TYPE_SAVINGS))
				f.check(t, app, ctx, bkavaPosition{wallet: 12, savings: 1, earn: 7})
				burn := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(12))
				alice.deliver(t, app, ctx, &burn)
				f.check(t, app, ctx, partial)
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
			})

			withApp(func(app *App) {
				ctx := nextProtocolBlock(t, app, &header, votes)
				f.check(t, app, ctx, partial)
				alice := f.alice
				rate := f.ukavaPerBKAVA
				withdraw := savings.NewMsgWithdraw(alice.addr, sdk.NewCoins(f.coin(1)))
				alice.deliver(t, app, ctx, &withdraw)
				f.check(t, app, ctx, bkavaPosition{wallet: 1, earn: 7, delegated: 12})

				// A wallet holder can burn and undelegate without using Router.
				burn := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(1))
				undelegate := staking.NewMsgUndelegate(alice.addr, alice.validator, ukava(rate))
				alice.deliver(t, app, ctx, &burn, undelegate)
				f.check(t, app, ctx, bkavaPosition{earn: 7, delegated: 12, unbonding: 1})

				// Router amounts are in ukava, while Liquid burns validator-specific bKAVA.
				alice.deliver(t, app, ctx, router.NewMsgWithdrawBurn(alice.addr, alice.validator, ukava(2*rate)))
				f.check(t, app, ctx, bkavaPosition{earn: 5, delegated: 14, unbonding: 1})
				alice.deliver(t, app, ctx, router.NewMsgWithdrawBurnUndelegate(alice.addr, alice.validator, ukava(5*rate)))
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
				// Staking combines both undelegations made in the same block.
				f.check(t, app, app.NewContext(true, header), bkavaPosition{delegated: 14, unbonding: 6})
			})
		})
	}
}

type bkavaFixture struct {
	alice         protocolUser
	bob           sdk.AccAddress
	denom         string
	ukavaPerBKAVA int64
}

func (f bkavaFixture) coin(amount int64) sdk.Coin {
	return sdk.NewInt64Coin(f.denom, amount*1_000_000)
}

func seedBKAVA(t *testing.T, app *App, ctx sdk.Context, txConfig client.TxConfig) bkavaFixture {
	t.Helper()
	return seedBKAVAWithBacking(t, app, ctx, txConfig, 25_000_000)
}

// Seed already outstanding bKAVA without invoking any mint or deposit messages.
// Alice owns 6 in her wallet, 4 in Savings and 8 of 12 Earn shares. Bob owns
// the other 4 shares. Earn's single Savings deposit backs all 12 shares with 15 bKAVA.
func seedBKAVAWithBacking(
	t *testing.T, app *App, ctx sdk.Context, txConfig client.TxConfig, backing int64,
) bkavaFixture {
	t.Helper()
	val, found := app.stakingKeeper.GetValidatorByConsAddr(ctx, ctx.BlockHeader().ProposerAddress)
	require.True(t, found)
	key := secp256k1.GenPrivKeyFromSecret([]byte("Alice"))
	f := bkavaFixture{
		alice: protocolUser{
			key: key, addr: sdk.AccAddress(key.PubKey().Address()), validator: val.GetOperator(),
			txConfig: txConfig, fee: ukava(100_000),
		},
		bob:           sdk.AccAddress(secp256k1.GenPrivKeyFromSecret([]byte("Bob")).PubKey().Address()),
		denom:         app.liquidKeeper.GetLiquidStakingTokenDenom(val.GetOperator()),
		ukavaPerBKAVA: 1_000_000,
	}
	funds := TestApp{App: *app}
	seedLiquidDelegation(t, app, ctx, val, backing)
	require.NoError(t, funds.FundAccount(ctx, f.alice.addr, sdk.NewCoins(ukava(2_000_000), f.coin(6))))
	require.NoError(t, funds.FundAccount(ctx, f.bob, sdk.NewCoins(ukava(1_000_000))))
	require.NoError(t, funds.FundModuleAccount(ctx, savings.ModuleAccountName, sdk.NewCoins(f.coin(19))))
	earnAddr := app.accountKeeper.GetModuleAccount(ctx, earn.ModuleName).GetAddress()
	app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(f.alice.addr, sdk.NewCoins(f.coin(4))))
	app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(earnAddr, sdk.NewCoins(f.coin(15))))
	app.earnKeeper.SetVaultRecord(ctx, earn.NewVaultRecord(f.denom, sdk.NewDec(12_000_000)))
	setShares := func(owner sdk.AccAddress, shares int64) {
		s := earn.NewVaultShares(earn.NewVaultShare(f.denom, sdk.NewDec(shares)))
		app.earnKeeper.SetVaultShareRecord(ctx, earn.NewVaultShareRecord(owner, s))
	}
	setShares(f.alice.addr, 8_000_000)
	setShares(f.bob, 4_000_000)
	return f
}

// Alice's position in whole bKAVA equivalents, including the shares already
// redeemed or sent to unbonding. Bob's 5 bKAVA stay in Earn throughout.
type bkavaPosition struct {
	wallet, savings, earn, delegated, unbonding int64
}

func (f bkavaFixture) check(t *testing.T, app *App, ctx sdk.Context, want bkavaPosition) {
	t.Helper()
	alice := f.alice
	custody := want.savings + want.earn + 5
	outstanding := custody + want.wallet
	earnAddr := app.accountKeeper.GetModuleAddress(earn.ModuleName)
	savingsAddr := app.accountKeeper.GetModuleAddress(savings.ModuleAccountName)
	require.Equal(t, f.coin(want.wallet), app.bankKeeper.GetBalance(ctx, alice.addr, f.denom))
	require.Equal(t, f.coin(0), app.bankKeeper.GetBalance(ctx, f.bob, f.denom))
	require.Equal(t, f.coin(0), app.bankKeeper.GetBalance(ctx, earnAddr, f.denom))
	require.Equal(t, f.coin(custody), app.bankKeeper.GetBalance(ctx, savingsAddr, f.denom))
	require.Equal(t, f.coin(outstanding), app.bankKeeper.GetSupply(ctx, f.denom))
	direct, found := app.savingsKeeper.GetDeposit(ctx, alice.addr)
	require.Equal(t, want.savings > 0, found)
	require.Equal(t, f.coin(want.savings).Amount, direct.Amount.AmountOf(f.denom))
	backing, found := app.savingsKeeper.GetDeposit(ctx, earnAddr)
	require.True(t, found)
	require.Equal(t, f.coin(want.earn+5).Amount, backing.Amount.AmountOf(f.denom))

	f.checkVault(t, app, ctx, want.earn)

	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
	backed, found := app.stakingKeeper.GetDelegation(ctx, backer, alice.validator)
	require.True(t, found)
	require.Equal(t, sdk.NewDec(outstanding*1_000_000), backed.Shares)
	personal, found := app.stakingKeeper.GetDelegation(ctx, alice.addr, alice.validator)
	require.Equal(t, want.delegated > 0, found)
	if found {
		require.Equal(t, sdk.NewDec(want.delegated*1_000_000), personal.Shares)
	}
	unbonding, found := app.stakingKeeper.GetUnbondingDelegation(ctx, alice.addr, alice.validator)
	require.Equal(t, want.unbonding > 0, found)
	if found {
		require.Len(t, unbonding.Entries, 1)
		require.Equal(t, ukava(want.unbonding*f.ukavaPerBKAVA).Amount, unbonding.Entries[0].Balance)
	}

	f.checkVotingPower(t, app, ctx, 20-want.unbonding)
}

// Settlement returns Alice's direct deposit and vault allocation, and
// Bob's vault allocation. Their bKAVA remains backed on the same validator.
func (f bkavaFixture) checkReturned(t *testing.T, app *App, ctx sdk.Context) {
	t.Helper()
	require.Equal(t, f.coin(20), app.bankKeeper.GetBalance(ctx, f.alice.addr, f.denom))
	require.Equal(t, f.coin(5), app.bankKeeper.GetBalance(ctx, f.bob, f.denom))
	require.Equal(t, f.coin(25), app.bankKeeper.GetSupply(ctx, f.denom))
	require.Empty(t, app.savingsKeeper.GetAllDeposits(ctx))
	require.Empty(t, app.earnKeeper.GetAllVaultShareRecords(ctx))
	require.Empty(t, app.earnKeeper.GetAllVaultRecords(ctx))
	backer := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
	d, ok := app.stakingKeeper.GetDelegation(ctx, backer, f.alice.validator)
	require.True(t, ok)
	require.Equal(t, sdk.NewDec(25_000_000), d.Shares)
	f.checkVotingPower(t, app, ctx, 20)
	checkSavingsInvariants(t, app, ctx)
}

func (f bkavaFixture) checkVotingPower(t *testing.T, app *App, ctx sdk.Context, aliceBKAVA int64) {
	t.Helper()
	// Tally consumes votes. Discard the votes and any tally writes.
	cache, _ := ctx.CacheContext()
	app.govKeeper.SetVote(cache, gov.NewVote(1, f.alice.addr, gov.NewNonSplitVoteOption(gov.OptionYes), ""))
	app.govKeeper.SetVote(cache, gov.NewVote(1, f.bob, gov.NewNonSplitVoteOption(gov.OptionNo), ""))
	_, _, tally := app.govKeeper.Tally(cache, gov.Proposal{Id: 1})
	require.Equal(t, ukava(aliceBKAVA*f.ukavaPerBKAVA).Amount.String(), tally.YesCount)
	require.Equal(t, ukava(5*f.ukavaPerBKAVA).Amount.String(), tally.NoCount)
}

// Each bKAVA here corresponds to 0.8 Earn shares even after a slash.
func (f bkavaFixture) checkVault(t *testing.T, app *App, ctx sdk.Context, aliceAmount int64) {
	t.Helper()
	total, found := app.earnKeeper.GetVaultTotalShares(ctx, f.denom)
	require.True(t, found)
	require.Equal(t, sdk.NewDec((aliceAmount+5)*800_000), total.Amount)
	checkOwner := func(addr sdk.AccAddress, amount int64) {
		t.Helper()
		shares, found := app.earnKeeper.GetVaultAccountShares(ctx, addr)
		require.Equal(t, amount > 0, found)
		if found {
			require.Equal(t, sdk.NewDec(amount*800_000), shares.AmountOf(f.denom))
			value, err := app.earnKeeper.GetVaultAccountValue(ctx, f.denom, addr)
			require.NoError(t, err)
			require.Equal(t, f.coin(amount), value)
		}
	}
	checkOwner(f.alice.addr, aliceAmount)
	checkOwner(f.bob, 5)
}

func (f bkavaFixture) checkRejectedExits(t *testing.T, app *App, ctx sdk.Context, initial bkavaPosition) {
	t.Helper()
	alice := f.alice
	reject := func(want *errorsmod.Error, msgs ...sdk.Msg) {
		t.Helper()
		result := alice.tryDeliver(t, app, ctx, msgs...)
		require.Equal(t, want.Codespace(), result.Codespace, result.Log)
		require.Equal(t, want.ABCICode(), result.Code, result.Log)
		f.check(t, app, ctx, initial)
	}
	burn := liquid.NewMsgBurnDerivative(alice.addr, alice.validator, f.coin(7))
	reject(sdkerrors.ErrInsufficientFunds, &burn)
	unbond := liquid.NewMsgBurnUndelegate(alice.addr, alice.validator, f.coin(7))
	reject(sdkerrors.ErrInsufficientFunds, &unbond)

	wrongDenom := savings.NewMsgWithdraw(alice.addr, sdk.NewCoins(ukava(1)))
	reject(savings.ErrInvalidWithdrawDenom, &wrongDenom)

	// Alice cannot withdraw Bob's backing. Roll back the valid first withdrawal too.
	withdraw := savings.NewMsgWithdraw(alice.addr, sdk.NewCoins(f.coin(1)))
	overdraw := earn.NewMsgWithdraw(alice.addr.String(), f.coin(11), earn.STRATEGY_TYPE_SAVINGS)
	reject(earn.ErrInsufficientValue, &withdraw, overdraw)
}
