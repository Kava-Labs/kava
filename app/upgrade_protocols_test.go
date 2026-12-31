package app

import (
	"math/rand"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/libs/log"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	distr "github.com/cosmos/cosmos-sdk/x/distribution/types"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	upgrade "github.com/cosmos/cosmos-sdk/x/upgrade/types"
	"github.com/stretchr/testify/require"

	kavaparams "github.com/kava-labs/kava/app/params"
	cdp "github.com/kava-labs/kava/x/cdp/types"
	committee "github.com/kava-labs/kava/x/committee/types"
	earn "github.com/kava-labs/kava/x/earn/types"
	hard "github.com/kava-labs/kava/x/hard/types"
	incentive "github.com/kava-labs/kava/x/incentive/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	router "github.com/kava-labs/kava/x/router/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

// Each call reopens the same database with a new app.
func newProtocolAppRunner(t *testing.T, chainID string, config kavaparams.EncodingConfig) func(func(*App)) {
	t.Helper()
	home := t.TempDir()
	return func(run func(*App)) {
		t.Helper()
		db, err := dbm.NewGoLevelDB("application", home)
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Close()) }()
		app := NewApp(log.NewNopLogger(), db, home, nil, config, DefaultOptions, baseapp.SetChainID(chainID))
		defer func() { require.NoError(t, app.Close()) }()
		run(app)
	}
}

func nextProtocolBlock(t *testing.T, app *App, header *tmproto.Header, votes []abci.VoteInfo) sdk.Context {
	t.Helper()
	require.Equal(t, header.Height, app.LastBlockHeight())
	header.Height++
	header.Time = header.Time.Add(6 * time.Second)
	app.BeginBlock(abci.RequestBeginBlock{Header: *header, LastCommitInfo: abci.CommitInfo{Votes: votes}})
	return app.NewContext(false, *header)
}

// Fresh state exercises the original withdrawals. The upgrade returns
// Savings positions before the user exits HARD, CDP and Liquid.
func TestV029ProtocolFlows(t *testing.T) {
	for _, mode := range []string{"fresh", "upgrade"} {
		t.Run(mode, func(t *testing.T) {
			migrate := mode == "upgrade"
			genesis := internalTestnetGenesis(t)
			config := MakeEncodingConfig()
			withApp := newProtocolAppRunner(t, genesis.ChainID, config)
			var header tmproto.Header
			var votes []abci.VoteInfo
			var initialReserve sdk.Coins
			reserve := func(app *App, ctx sdk.Context) sdk.Coins {
				addr := app.accountKeeper.GetModuleAddress(kavadist.KavaDistMacc)
				return app.bankKeeper.GetAllBalances(ctx, addr)
			}
			commit := func(app *App) {
				t.Helper()
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()
				ctx := app.NewContext(true, header)
				requireRetiredIncentive(t, app, ctx)
				requireSwapRetired(t, app, ctx)
				require.Equal(t, initialReserve, reserve(app, ctx))
			}

			key := secp256k1.GenPrivKeyFromSecret([]byte("protocol test"))
			user := protocolUser{
				key: key, addr: sdk.AccAddress(key.PubKey().Address()), txConfig: config.TxConfig,
				fee: sdk.NewInt64Coin("ukava", 100_000),
			}
			withApp(func(app *App) {
				header, votes = initInternalTestnet(t, app, genesis)
				ctx := nextProtocolBlock(t, app, &header, votes)
				initialReserve = reserve(app, ctx)
				val, found := app.stakingKeeper.GetValidatorByConsAddr(ctx, header.ProposerAddress)
				require.True(t, found)
				user.validator = val.GetOperator()
				seedLiquidDelegation(t, app, ctx, val, 10_000_000)
				user.enter(t, app, ctx)
				before := app.bankKeeper.GetAllBalances(ctx, user.addr)
				checkVaults := expectVaultsUnchanged(t, app, ctx)
				requireSwapRetired(t, app, ctx)
				requireRetiredIncentive(t, app, ctx)
				liquidAddr := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
				liquidBefore := app.bankKeeper.GetAllBalances(ctx, liquidAddr)
				if migrate {
					versions := app.upgradeKeeper.GetModuleVersionMap(ctx)
					versions[incentive.ModuleName], versions[committee.ModuleName], versions[savings.ModuleName] = 1, 2, 1
					app.upgradeKeeper.SetModuleVersionMap(ctx, versions)
					ctx.KVStore(app.keys[incentive.StoreKey]).Set([]byte{1, 2}, []byte("claim"))
					// An active v1 bKAVA period used to withdraw Liquid's staking
					// rewards into KavaDist. Even the upgrade block must skip it.
					old := ctx.KVStore(app.keys[params.StoreKey])
					old.Set([]byte("savings/SupportedDenoms"), []byte(`["bkava","usdx","ukava"]`))
					old.Set([]byte("incentive/ClaimEnd"), []byte(`"2030-02-01T00:00:00Z"`))
					old.Set([]byte("incentive/EarnRewardPeriods"), []byte(
						`[{"active":true,"collateral_type":"bkava","start":"2025-01-01T00:00:00Z","end":"2030-01-01T00:00:00Z",`+
							`"rewards_per_second":[{"denom":"ukava","amount":"31891"}]}]`))
					plan := upgrade.Plan{Name: t.Name(), Height: header.Height + 1}
					require.NoError(t, app.upgradeKeeper.ScheduleUpgrade(ctx, plan))
					calls := registerRehearsalUpgrade(app, plan.Name)
					defer func() { require.Equal(t, 1, *calls) }()
				}
				app.EndBlock(abci.RequestEndBlock{Height: header.Height})
				app.Commit()

				ctx = nextProtocolBlock(t, app, &header, votes)
				requireRetiredIncentive(t, app, ctx)
				require.Equal(t, liquidBefore, app.bankKeeper.GetAllBalances(ctx, liquidAddr))
				require.Equal(t, initialReserve, reserve(app, ctx))
				requireRetiredSubspace(t, app, ctx, savings.ModuleName)
				if migrate {
					bkava := sdk.NewInt64Coin(app.liquidKeeper.GetLiquidStakingTokenDenom(user.validator), 10_000_000)
					require.Equal(t, before.Add(bkava, ukava(5_000_000), usdx(4_000_000)),
						app.bankKeeper.GetAllBalances(ctx, user.addr))
					require.Empty(t, app.savingsKeeper.GetAllDeposits(ctx))
					checkSavingsInvariants(t, app, ctx)
				} else {
					checkVaults(ctx)
				}
				requireSwapRetired(t, app, ctx)
				user.modify(t, app, ctx, migrate)
				commit(app)
			})

			withApp(func(app *App) {
				if migrate {
					calls := registerRehearsalUpgrade(app, t.Name())
					defer func() { require.Zero(t, *calls) }()
				}
				ctx := nextProtocolBlock(t, app, &header, votes)
				info, found := app.slashingKeeper.GetValidatorSigningInfo(ctx, header.ProposerAddress)
				require.True(t, found)
				require.Equal(t, header.Height-genesis.InitialHeight, info.IndexOffset)
				requireRetiredSubspace(t, app, ctx, savings.ModuleName)
				requireSwapRetired(t, app, ctx)
				user.exit(t, app, ctx, migrate)
				user.liquidate(t, app, ctx)
				commit(app)
			})
		})
	}
}

type protocolUser struct {
	addr      sdk.AccAddress
	validator sdk.ValAddress
	key       *secp256k1.PrivKey
	txConfig  client.TxConfig
	fee       sdk.Coin
}

func (u protocolUser) deliver(t *testing.T, app *App, ctx sdk.Context, msgs ...sdk.Msg) {
	t.Helper()
	result := u.tryDeliver(t, app, ctx, msgs...)
	require.Zero(t, result.Code, result.Log)
}

func (u protocolUser) tryDeliver(t *testing.T, app *App, ctx sdk.Context, msgs ...sdk.Msg) abci.ResponseDeliverTx {
	t.Helper()
	return app.DeliverTx(abci.RequestDeliverTx{Tx: u.signedTx(t, app, ctx, msgs...)})
}

func (u protocolUser) signedTx(t *testing.T, app *App, ctx sdk.Context, msgs ...sdk.Msg) []byte {
	t.Helper()
	acc := app.accountKeeper.GetAccount(ctx, u.addr)
	rng := rand.New(rand.NewSource(1)) //nolint:gosec // The SDK uses this to generate a repeatable test memo.
	tx, err := sims.GenSignedMockTx(rng, u.txConfig, msgs, sdk.NewCoins(u.fee), 8_000_000, ctx.ChainID(),
		[]uint64{acc.GetAccountNumber()}, []uint64{acc.GetSequence()}, u.key)
	require.NoError(t, err)
	bz, err := u.txConfig.TxEncoder()(tx)
	require.NoError(t, err)
	return bz
}

func ukava(n int64) sdk.Coin { return sdk.NewInt64Coin("ukava", n) }
func usdx(n int64) sdk.Coin  { return sdk.NewInt64Coin("usdx", n) }
func bnb(n int64) sdk.Coin   { return sdk.NewInt64Coin("bnb", n) }

func (u protocolUser) enter(t *testing.T, app *App, ctx sdk.Context) {
	bkava := sdk.NewInt64Coin(app.liquidKeeper.GetLiquidStakingTokenDenom(u.validator), 10_000_000)
	funds := sdk.NewCoins(bnb(110_000_000), ukava(490_000_000), usdx(100_000_000), bkava)
	require.NoError(t, TestApp{App: *app}.FundAccount(ctx, u.addr, funds))
	create := cdp.NewMsgCreateCDP(u.addr, bnb(100_000_000), usdx(20_000_000), "bnb-a")
	deposit := hard.NewMsgDeposit(u.addr, sdk.NewCoins(ukava(100_000_000)))
	borrow := hard.NewMsgBorrow(u.addr, sdk.NewCoins(ukava(20_000_000)))
	u.deliver(t, app, ctx, &create, &deposit, &borrow,
		staking.NewMsgDelegate(u.addr, u.validator, ukava(50_000_000)))

	direct := sdk.NewCoins(usdx(4_000_000))
	require.NoError(t, app.bankKeeper.SendCoinsFromAccountToModule(ctx, u.addr, savings.ModuleName, direct))
	app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(u.addr, direct))
	seedEarnVaults(t, app, ctx, u.addr, sdk.NewCoins(ukava(5_000_000), bkava), sdk.NewCoins(usdx(5_000_000)))
}

// seedEarnVaults sets up one owner's existing, fully backed vaults with one
// share per base unit. The only open deposit path here is HARD's.
func seedEarnVaults(t *testing.T, app *App, ctx sdk.Context, owner sdk.AccAddress, saved, lent sdk.Coins) {
	t.Helper()
	addr := app.accountKeeper.GetModuleAccount(ctx, earn.ModuleName).GetAddress()
	require.NoError(t, app.bankKeeper.SendCoinsFromAccountToModule(ctx, owner, savings.ModuleName, saved))
	app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(addr, saved))
	if !lent.Empty() {
		require.NoError(t, app.bankKeeper.SendCoinsFromAccountToModule(ctx, owner, earn.ModuleName, lent))
		require.NoError(t, app.hardKeeper.Deposit(ctx, addr, lent))
	}
	shares := earn.NewVaultShares()
	for _, coin := range saved.Add(lent...) {
		vault := earn.NewVaultRecord(coin.Denom, sdk.NewDecFromInt(coin.Amount))
		app.earnKeeper.SetVaultRecord(ctx, vault)
		shares = shares.Add(vault.TotalShares)
	}
	app.earnKeeper.SetVaultShareRecord(ctx, earn.NewVaultShareRecord(owner, shares))
}

func (u protocolUser) modify(t *testing.T, app *App, ctx sdk.Context, settled bool) {
	bkava := app.liquidKeeper.GetLiquidStakingTokenDenom(u.validator)
	for _, amount := range []sdk.Coin{usdx(5_000_000), ukava(5_000_000), sdk.NewInt64Coin(bkava, 10_000_000)} {
		if settled && amount.Denom != "usdx" {
			_, found := app.earnKeeper.GetVaultRecord(ctx, amount.Denom)
			require.False(t, found)
			continue
		}
		value, err := app.earnKeeper.GetVaultAccountValue(ctx, amount.Denom, u.addr)
		require.NoError(t, err)
		require.Equal(t, amount, value)
	}
	draw := cdp.NewMsgDrawDebt(u.addr, "bnb-a", usdx(1_000_000))
	repay := hard.NewMsgRepay(u.addr, u.addr, sdk.NewCoins(ukava(21_000_000)))
	u.deliver(t, app, ctx, &draw, &repay)
	_, found := app.hardKeeper.GetBorrow(ctx, u.addr)
	require.False(t, found)
}

// Calculate the ordinary distribution payout independently of the message path.
func (u protocolUser) afterRewards(t *testing.T, app *App, ctx sdk.Context, addr sdk.AccAddress) sdk.Coins {
	t.Helper()
	ref, _ := ctx.CacheContext()
	rewards, err := app.distrKeeper.WithdrawDelegationRewards(ref, addr, u.validator)
	require.NoError(t, err)
	require.True(t, rewards.AmountOf("ukava").IsPositive())
	return app.bankKeeper.GetAllBalances(ctx, addr).Add(rewards...)
}

func (u protocolUser) exit(t *testing.T, app *App, ctx sdk.Context, settled bool) {
	// Delegation changes also settle rewards, so withdraw before the bKAVA exit.
	wantUser := u.afterRewards(t, app, ctx, u.addr)
	u.deliver(t, app, ctx, distr.NewMsgWithdrawDelegatorReward(u.addr, u.validator))
	require.Equal(t, wantUser, app.bankKeeper.GetAllBalances(ctx, u.addr).Add(u.fee))

	// Liquid is the bKAVA delegator. Undelegation pays its staking rewards to
	// the module account while returning the user's full principal to unbonding.
	liquidAddr := app.accountKeeper.GetModuleAddress(liquid.ModuleAccountName)
	wantLiquid := u.afterRewards(t, app, ctx, liquidAddr)
	withdraw := hard.NewMsgWithdraw(u.addr, sdk.NewCoins(ukava(110_000_000)))
	repay := cdp.NewMsgRepayDebt(u.addr, "bnb-a", usdx(22_000_000))
	lent := earn.NewMsgWithdraw(u.addr.String(), usdx(5_000_000), earn.STRATEGY_TYPE_HARD)
	if settled {
		bkava := sdk.NewInt64Coin(app.liquidKeeper.GetLiquidStakingTokenDenom(u.validator), 10_000_000)
		unbond := liquid.NewMsgBurnUndelegate(u.addr, u.validator, bkava)
		u.deliver(t, app, ctx, &withdraw, &repay, lent, &unbond)
	} else {
		unsave := savings.NewMsgWithdraw(u.addr, sdk.NewCoins(usdx(4_000_000)))
		u.deliver(t, app, ctx, &withdraw, &unsave, &repay, lent,
			earn.NewMsgWithdraw(u.addr.String(), ukava(5_000_000), earn.STRATEGY_TYPE_SAVINGS),
			router.NewMsgWithdrawBurnUndelegate(u.addr, u.validator, ukava(10_000_000)))
	}
	require.Equal(t, wantLiquid, app.bankKeeper.GetAllBalances(ctx, liquidAddr))
	_, found := app.hardKeeper.GetDeposit(ctx, u.addr)
	require.False(t, found)
	_, found = app.savingsKeeper.GetDeposit(ctx, u.addr)
	require.False(t, found)
	_, found = app.earnKeeper.GetVaultAccountShares(ctx, u.addr)
	require.False(t, found)
	require.Equal(t, bnb(110_000_000), app.bankKeeper.GetBalance(ctx, u.addr, "bnb"))
	require.Equal(t, usdx(100_000_000), app.bankKeeper.GetBalance(ctx, u.addr, "usdx"))
	unbonding, found := app.stakingKeeper.GetUnbondingDelegation(ctx, u.addr, u.validator)
	require.True(t, found)
	require.Len(t, unbonding.Entries, 1)
	require.Equal(t, ukava(10_000_000).Amount, unbonding.Entries[0].Balance)
	require.True(t, app.bankKeeper.GetSupply(ctx, app.liquidKeeper.GetLiquidStakingTokenDenom(u.validator)).IsZero())
	delegation, found := app.stakingKeeper.GetDelegation(ctx, u.addr, u.validator)
	require.True(t, found)
	require.Equal(t, sdk.NewDec(50_000_000), delegation.Shares)
}

func (u protocolUser) liquidate(t *testing.T, app *App, ctx sdk.Context) {
	// Create a second CDP and drop its liquidation price to force an auction.
	create := cdp.NewMsgCreateCDP(u.addr, bnb(100_000_000), usdx(20_000_000), "bnb-a")
	u.deliver(t, app, ctx, &create)
	market, found := app.pricefeedKeeper.GetMarket(ctx, "bnb:usd:30")
	require.True(t, found)
	require.NotEmpty(t, market.Oracles)
	expires := ctx.BlockTime().Add(time.Hour)
	_, err := app.pricefeedKeeper.SetPrice(ctx, market.Oracles[0], market.MarketID, sdk.OneDec(), expires)
	require.NoError(t, err)
	require.NoError(t, app.pricefeedKeeper.SetCurrentPrices(ctx, market.MarketID))
	liquidate := cdp.NewMsgLiquidate(u.addr, u.addr, "bnb-a")
	u.deliver(t, app, ctx, &liquidate)
	_, found = app.cdpKeeper.GetCdpByOwnerAndCollateralType(ctx, u.addr, "bnb-a")
	require.False(t, found)
	auctions := app.auctionKeeper.GetAllAuctions(ctx)
	require.Len(t, auctions, 1)
	require.Equal(t, bnb(99_000_000), auctions[0].GetLot())
}
