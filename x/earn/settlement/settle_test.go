package settlement_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/x/earn/settlement"
	"github.com/kava-labs/kava/x/earn/types"
	hard "github.com/kava-labs/kava/x/hard/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

const hardDenom = "usdx"

// Set the Kava prefixes before any allocation test can cache an address.
func TestMain(m *testing.M) {
	app.SetSDKConfig()
	os.Exit(m.Run())
}

func savingsSettlement(a *app.TestApp) settlement.SavingsSettlement {
	vaults := a.GetEarnKeeper()
	return settlement.SavingsSettlement{
		EarnKey: a.GetKVStoreKey(types.StoreKey), SavingsKey: a.GetKVStoreKey(savings.StoreKey),
		HardKey: a.GetKVStoreKey(hard.StoreKey), Codec: a.AppCodec(),
		Vaults: &vaults, Accounts: a.GetAccountKeeper(), Bank: a.GetBankKeeper(),
	}
}

func address(b byte) sdk.AccAddress { return bytes.Repeat([]byte{b}, 20) }

func amount(d string, n int64) sdk.Coin { return sdk.NewInt64Coin(d, n) }

func weight(d, n string) types.VaultShare {
	return types.NewVaultShare(d, sdk.MustNewDecFromStr(n))
}

func newSavingsApp() (*app.TestApp, sdk.Context) {
	a := app.NewTestApp().InitializeFromGenesisStates()
	return &a, a.NewContext(false, tmproto.Header{Height: 2, Time: time.Unix(100, 0)})
}

func TestSettleSavingsEmptyAndDirect(t *testing.T) {
	a, ctx := newSavingsApp()
	s := savingsSettlement(a)
	earn := s.Accounts.GetModuleAddress(types.ModuleName)
	require.Nil(t, s.Accounts.GetAccount(ctx, earn))
	require.NoError(t, s.Settle(ctx))
	require.Empty(t, ctx.EventManager().Events())

	deposit := sdk.NewCoins(amount("ukava", 3))
	require.NoError(t, a.FundAccount(ctx, address(1), deposit))
	require.NoError(t, a.FundModuleAccount(ctx, savings.ModuleName, deposit))
	a.GetSavingsKeeper().SetDeposit(ctx, savings.NewDeposit(address(1), deposit))
	// A first bank transfer to an unused Earn address creates a base account.
	idle, _ := ctx.CacheContext()
	require.NoError(t, a.GetBankKeeper().SendCoins(idle, address(1), earn, deposit))
	account := s.Accounts.GetAccount(idle, earn)
	require.IsType(t, &auth.BaseAccount{}, account)
	require.NoError(t, s.Settle(idle))
	require.Equal(t, account, s.Accounts.GetAccount(idle, earn))
	require.Equal(t, deposit, s.Bank.GetAllBalances(idle, earn))
	require.Equal(t, deposit, s.Bank.GetAllBalances(idle, address(1)))

	require.NoError(t, s.Settle(ctx))
	require.Equal(t, deposit.Add(deposit...), s.Bank.GetAllBalances(ctx, address(1)))
	require.Empty(t, a.GetSavingsKeeper().GetAllDeposits(ctx))
	require.Nil(t, s.Accounts.GetAccount(ctx, earn))
}

// The first owner has shares in both strategies and a direct deposit.
// The second has a positive share but loses a tie for the only BNB.
// The fourth has a direct deposit and only HARD shares.
func setupSavings(t *testing.T) (*app.TestApp, sdk.Context, sdk.Coins) {
	t.Helper()
	a, ctx := newSavingsApp()
	earn := a.GetEarnKeeper()
	earn.SetParams(ctx, types.NewParams(types.AllowedVaults{
		{Denom: hardDenom, Strategies: types.StrategyTypes{types.STRATEGY_TYPE_HARD}},
		{Denom: "ukava", Strategies: types.StrategyTypes{types.STRATEGY_TYPE_SAVINGS}},
		{Denom: "bnb", Strategies: types.StrategyTypes{types.STRATEGY_TYPE_SAVINGS}},
	}))
	for _, d := range []types.VaultShare{weight(hardDenom, "7"), weight("ukava", "3"), weight("bnb", "1")} {
		earn.SetVaultRecord(ctx, types.VaultRecord{TotalShares: d})
	}
	owners := []types.VaultShares{
		{weight("bnb", "0.5"), weight("ukava", "2.5"), weight(hardDenom, "5")},
		{weight("bnb", "0.5")}, {weight("ukava", "0.5")}, {weight(hardDenom, "2")},
	}
	for i := byte(4); i > 0; i-- {
		owner := address(i)
		require.NoError(t, a.FundAccount(ctx, owner, sdk.NewCoins(amount("ukava", 9))))
		earn.SetVaultShareRecord(ctx, types.NewVaultShareRecord(owner, owners[i-1]))
	}
	module := a.GetAccountKeeper().GetModuleAccount(ctx, types.ModuleName).GetAddress()
	require.NoError(t, a.FundModuleAccount(ctx, types.ModuleName, sdk.NewCoins(amount("ukava", 11))))
	a.GetHardKeeper().SetDeposit(ctx, hard.NewDeposit(module, sdk.NewCoins(amount(hardDenom, 7)),
		hard.SupplyInterestFactors{hard.NewSupplyInterestFactor(hardDenom, sdk.OneDec())}))
	orphan := liquid.GetLiquidStakingTokenDenom(liquid.DefaultDerivativeDenom, sdk.ValAddress(address(8)))
	retained := sdk.NewCoins(amount(orphan, 2))
	for _, d := range []savings.Deposit{
		savings.NewDeposit(address(4), sdk.NewCoins(amount("bnb", 1))),
		savings.NewDeposit(module, retained.Add(amount("bnb", 1), amount("ukava", 7))),
		savings.NewDeposit(address(1), sdk.NewCoins(amount("ukava", 3), amount(hardDenom, 2))),
	} {
		a.GetSavingsKeeper().SetDeposit(ctx, d)
		require.NoError(t, a.FundModuleAccount(ctx, savings.ModuleName, d.Amount))
	}
	return a, ctx.WithEventManager(sdk.NewEventManager()), retained
}

func TestSettleSavings(t *testing.T) {
	a, ctx, retained := setupSavings(t)
	s := savingsSettlement(a)
	ak := a.GetAccountKeeper()
	earn := a.GetEarnKeeper()
	module := ak.GetModuleAddress(types.ModuleName)
	sender := ak.GetModuleAddress(savings.ModuleName)
	base := ak.GetAccount(ctx, address(1)).(*auth.BaseAccount)
	locked := vesting.NewPeriodicVestingAccount(base, sdk.NewCoins(amount("ukava", 9)), ctx.BlockTime().Unix(),
		vesting.Periods{{Length: 3600, Amount: sdk.NewCoins(amount("ukava", 9))}})
	ak.SetAccount(ctx, locked)
	before := snapshot(a, ctx)
	require.NoError(t, s.Settle(ctx))
	require.Equal(t, locked, ak.GetAccount(ctx, address(1)))
	require.Equal(t, "1bnb,9ukava,2usdx", s.Bank.SpendableCoins(ctx, address(1)).String())
	require.Equal(t, "9ukava", s.Bank.GetAllBalances(ctx, address(2)).String())
	require.Equal(t, "10ukava", s.Bank.GetAllBalances(ctx, address(3)).String())
	require.Equal(t, "1bnb,9ukava", s.Bank.GetAllBalances(ctx, address(4)).String())
	require.Equal(t, "11ukava", s.Bank.GetAllBalances(ctx, module).String())
	require.Equal(t, retained, s.Bank.GetAllBalances(ctx, sender))
	require.Equal(t, savings.Deposits{savings.NewDeposit(module, retained)}, a.GetSavingsKeeper().GetAllDeposits(ctx))
	require.Equal(t, types.VaultRecords{types.NewVaultRecord(hardDenom, sdk.NewDec(7))}, earn.GetAllVaultRecords(ctx))
	require.Equal(t, types.VaultShareRecords{
		types.NewVaultShareRecord(address(1), types.VaultShares{weight(hardDenom, "5")}),
		types.NewVaultShareRecord(address(4), types.VaultShares{weight(hardDenom, "2")}),
	}, earn.GetAllVaultShareRecords(ctx))
	after := snapshot(a, ctx)
	require.Equal(t, before[hard.StoreKey], after[hard.StoreKey])
	require.Equal(t, before[auth.StoreKey], after[auth.StoreKey])

	var events sdk.Events
	for _, ev := range ctx.EventManager().Events() {
		switch ev.Type {
		case "transfer", "earn_position_settled", "earn_vault_settled", "savings_deposit_settled":
			events = append(events, ev)
		}
	}
	attr := sdk.NewAttribute
	send := func(i byte, c string) sdk.Event {
		return sdk.NewEvent("transfer", attr("recipient", address(i).String()),
			attr("sender", sender.String()), attr("amount", c))
	}
	position := func(i byte, n, c string) sdk.Event {
		return sdk.NewEvent("earn_position_settled", attr("owner", address(i).String()), attr("shares", n), attr("amount", c))
	}
	vault := func(c, total string) sdk.Event {
		return sdk.NewEvent("earn_vault_settled", attr("sender", sender.String()), attr("depositor", module.String()),
			attr("assets", c), attr("total_shares", total), attr("positions", "2"))
	}
	direct := func(i byte, c string) sdk.Event {
		return sdk.NewEvent("savings_deposit_settled", attr("sender", sender.String()),
			attr("depositor", address(i).String()), attr("amount", c))
	}
	require.Equal(t, sdk.Events{
		send(1, "1bnb"), position(1, "0.500000000000000000", "1bnb"), position(2, "0.500000000000000000", "0bnb"),
		vault("1bnb", "1.000000000000000000"),
		send(1, "6ukava"), position(1, "2.500000000000000000", "6ukava"),
		send(3, "1ukava"), position(3, "0.500000000000000000", "1ukava"), vault("7ukava", "3.000000000000000000"),
		send(1, "3ukava,2usdx"), direct(1, "3ukava,2usdx"), send(4, "1bnb"), direct(4, "1bnb"),
	}, events)
	all := slices.Clone(ctx.EventManager().Events())
	require.NoError(t, s.Settle(ctx))
	require.Equal(t, after, snapshot(a, ctx))
	require.Equal(t, all, ctx.EventManager().Events())
}

func TestSettleSavingsNoRetainedBalance(t *testing.T) {
	a, ctx, coins := setupSavings(t)
	s := savingsSettlement(a)
	// This bKAVA belongs to a direct depositor instead of Earn.
	k := a.GetSavingsKeeper()
	d, ok := k.GetDeposit(ctx, s.Accounts.GetModuleAddress(types.ModuleName))
	require.True(t, ok)
	d.Amount = d.Amount.Sub(coins...)
	k.SetDeposit(ctx, d)
	d, ok = k.GetDeposit(ctx, address(4))
	require.True(t, ok)
	d.Amount = d.Amount.Add(coins...)
	k.SetDeposit(ctx, d)
	require.NoError(t, s.Settle(ctx))
	require.Empty(t, k.GetAllDeposits(ctx))
	require.Empty(t, s.Bank.GetAllBalances(ctx, s.Accounts.GetModuleAddress(savings.ModuleName)))
	require.Equal(t, d.Amount.Add(amount("ukava", 9)), s.Bank.GetAllBalances(ctx, address(4)))
	after := snapshot(a, ctx)
	require.NoError(t, s.Settle(ctx))
	require.Equal(t, after, snapshot(a, ctx))
}

// A final legacy withdrawal can leave any denomination in Earn's Savings
// deposit. Reopening one of those vaults before the upgrade gives its full
// balance to the current shareholders. A direct deposit is always separate.
func TestSettleSavingsResiduals(t *testing.T) {
	a, parent, previous := setupSavings(t)
	s := savingsSettlement(a)
	earn := a.GetEarnKeeper()
	k := a.GetSavingsKeeper()
	module := s.Accounts.GetModuleAddress(types.ModuleName)
	sender := s.Accounts.GetModuleAddress(savings.ModuleName)
	denom := previous[0].Denom
	other := liquid.GetLiquidStakingTokenDenom("bkava", sdk.ValAddress(address(9)))
	const stableDenom = "erc20/multichain/usdc"
	for _, reopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("reopened=%t", reopen), func(t *testing.T) {
			c, _ := parent.CacheContext()
			residual := sdk.NewCoins(amount(other, 1), amount(stableDenom, 17))
			d, ok := k.GetDeposit(c, module)
			require.True(t, ok)
			d.Amount = d.Amount.Add(residual...)
			direct := sdk.NewCoins(amount(other, 4), amount(stableDenom, 9))
			k.SetDeposit(c, savings.NewDeposit(address(3), direct))
			require.NoError(t, a.FundModuleAccount(c, savings.ModuleName, residual.Add(direct...)))
			want := residual.Add(previous...)
			credit := direct
			if reopen {
				// Seven new units enter a vault with two already in custody.
				p := earn.GetParams(c)
				p.AllowedVaults = append(p.AllowedVaults, types.AllowedVault{
					Denom: "bkava", Strategies: types.StrategyTypes{types.STRATEGY_TYPE_SAVINGS},
				})
				earn.SetParams(c, p)
				v := types.NewVaultRecord(denom, sdk.NewDec(7))
				earn.SetVaultRecord(c, v)
				r, ok := earn.GetVaultShareRecord(c, address(3))
				require.True(t, ok)
				r.Shares = r.Shares.Add(v.TotalShares)
				earn.SetVaultShareRecord(c, r)
				require.NoError(t, a.FundModuleAccount(c, savings.ModuleName, sdk.NewCoins(amount(denom, 7))))
				d.Amount = d.Amount.Add(amount(denom, 7))
				want = residual
				credit = direct.Add(amount(denom, 9))
			}
			k.SetDeposit(c, d)
			before := s.Bank.GetAllBalances(c, address(3))
			require.NoError(t, s.Settle(c))
			require.Equal(t, want, s.Bank.GetAllBalances(c, sender))
			require.Equal(t, savings.Deposits{savings.NewDeposit(module, want)}, k.GetAllDeposits(c))
			// The existing ukava vault also pays this owner one unit.
			require.Equal(t, before.Add(credit...).Add(amount("ukava", 1)), s.Bank.GetAllBalances(c, address(3)))
			again, _ := c.CacheContext()
			require.NoError(t, s.Settle(again))
			require.Empty(t, again.EventManager().Events())
			require.Equal(t, snapshot(a, c), snapshot(a, again))
		})
	}
}

func snapshot(a *app.TestApp, ctx sdk.Context) map[string]map[string][]byte {
	all := make(map[string]map[string][]byte)
	for _, name := range []string{auth.StoreKey, bank.StoreKey, types.StoreKey, savings.StoreKey, hard.StoreKey} {
		store := make(map[string][]byte)
		it := ctx.KVStore(a.GetKVStoreKey(name)).Iterator(nil, nil)
		for ; it.Valid(); it.Next() {
			store[string(it.Key())] = bytes.Clone(it.Value())
		}
		it.Close()
		all[name] = store
	}
	return all
}

type testBank struct {
	settlement.BankKeeper
	blocked   sdk.AccAddress
	locked    bool
	sends, at int
	after     func(sdk.Context) error
}

func (b *testBank) BlockedAddr(addr sdk.AccAddress) bool {
	return addr.Equals(b.blocked) || b.BankKeeper.BlockedAddr(addr)
}

func (b *testBank) SpendableCoins(ctx sdk.Context, addr sdk.AccAddress) sdk.Coins {
	if b.locked {
		return nil
	}
	return b.BankKeeper.SpendableCoins(ctx, addr)
}

func (b *testBank) SendCoinsFromModuleToAccount(ctx sdk.Context, from string, to sdk.AccAddress, amt sdk.Coins) error {
	b.sends++
	if err := b.BankKeeper.SendCoinsFromModuleToAccount(ctx, from, to, amt); err != nil {
		return fmt.Errorf("test payment: %w", err)
	}
	if b.after != nil && b.sends == b.at {
		return b.after(ctx)
	}
	return nil
}

func TestSettleSavingsRollback(t *testing.T) {
	a, parent, _ := setupSavings(t)
	ak := a.GetAccountKeeper()
	earn := a.GetEarnKeeper()
	module := ak.GetModuleAddress(types.ModuleName)
	community := ak.GetModuleAccount(parent, "community").GetAddress()
	require.False(t, a.GetBankKeeper().BlockedAddr(community))
	removeSupply := func(c sdk.Context) {
		c.KVStore(a.GetKVStoreKey(bank.StoreKey)).Delete(slices.Concat(bank.SupplyKey, []byte("bnb")))
	}
	failSend := func(_ sdk.Context, b *testBank) {
		b.after = func(sdk.Context) error { return errors.New("injected") }
	}
	removeOwner := func(c sdk.Context, owner sdk.AccAddress) { ak.RemoveAccount(c, ak.GetAccount(c, owner)) }
	for _, tc := range []struct {
		name, want string
		sends      int
		change     func(sdk.Context, *testBank)
	}{
		{"unknown Savings key", "invalid Savings deposit", 0, func(c sdk.Context, _ *testBank) {
			d := savings.NewDeposit(address(1), sdk.NewCoins(amount("bnb", 1)))
			c.KVStore(a.GetKVStoreKey(savings.StoreKey)).Set([]byte{3}, a.AppCodec().MustMarshal(&d))
		}},
		{"malformed deposit", "decode Savings", 0, func(c sdk.Context, _ *testBank) {
			c.KVStore(a.GetKVStoreKey(savings.StoreKey)).Set([]byte{1}, []byte{0xff})
		}},
		{"unassigned funds", "unassigned Savings", 0, func(c sdk.Context, _ *testBank) {
			require.NoError(t, a.FundModuleAccount(c, savings.ModuleName, sdk.NewCoins(amount("bnb", 1))))
		}},
		{"invalid bKAVA", "invalid bKAVA denomination", 0, func(c sdk.Context, _ *testBank) {
			fake := sdk.NewCoins(amount("bkava-invalid", 1))
			require.NoError(t, a.FundModuleAccount(c, savings.ModuleName, fake))
			a.GetSavingsKeeper().SetDeposit(c, savings.NewDeposit(address(3), fake))
		}},
		{"short custody", "insufficient Savings", 0, func(c sdk.Context, _ *testBank) {
			a.GetSavingsKeeper().SetDeposit(c, savings.NewDeposit(address(4), sdk.NewCoins(amount("bnb", 2))))
		}},
		{"unknown Earn key", "unexpected Earn key", 0, func(c sdk.Context, _ *testBank) {
			c.KVStore(a.GetKVStoreKey(types.StoreKey)).Set([]byte{0xff}, []byte{1})
		}},
		{"malformed vault", "decode Earn vault", 0, func(c sdk.Context, _ *testBank) {
			c.KVStore(a.GetKVStoreKey(types.StoreKey)).Set(types.VaultRecordKeyPrefix, []byte{0xff})
		}},
		{"empty vault", "invalid Earn vault", 0, func(c sdk.Context, _ *testBank) {
			earn.SetVaultRecord(c, types.NewVaultRecord("bnb", sdk.ZeroDec()))
		}},
		{"malformed owner", "decode Earn owner", 0, func(c sdk.Context, _ *testBank) {
			c.KVStore(a.GetKVStoreKey(types.StoreKey)).Set(types.VaultShareRecordKeyPrefix, []byte{0xff})
		}},
		{"wrong owner key", "invalid Earn owner", 0, func(c sdk.Context, _ *testBank) {
			r, _ := earn.GetVaultShareRecord(c, address(2))
			c.KVStore(a.GetKVStoreKey(types.StoreKey)).Set(slices.Concat(types.VaultShareRecordKeyPrefix, address(6).Bytes()),
				a.AppCodec().MustMarshal(&r))
		}},
		{"locked custody", "not fully spendable", 0, func(_ sdk.Context, b *testBank) { b.locked = true }},
		{"missing supply", "exceeds supply", 0, func(c sdk.Context, _ *testBank) { removeSupply(c) }},
		{"excess shares", "invalid shares", 0, func(c sdk.Context, _ *testBank) {
			earn.SetVaultRecord(c, types.NewVaultRecord("ukava", sdk.OneDec()))
		}},
		{"absent owner shares", "unaccounted", 0, func(c sdk.Context, _ *testBank) {
			earn.DeleteVaultShareRecord(c, address(2))
		}},
		{"owner without vault", "shares without a vault", 0, func(c sdk.Context, _ *testBank) {
			earn.DeleteVaultRecord(c, "bnb")
		}},
		{"both strategies back one vault", "invalid HARD backing", 0, func(c sdk.Context, _ *testBank) {
			d, _ := a.GetSavingsKeeper().GetDeposit(c, module)
			d.Amount = d.Amount.Add(amount(hardDenom, 1))
			a.GetSavingsKeeper().SetDeposit(c, d)
			require.NoError(t, a.FundModuleAccount(c, savings.ModuleName, sdk.NewCoins(amount(hardDenom, 1))))
		}},
		{"wrong HARD supply", "unaccounted", 0, func(c sdk.Context, _ *testBank) {
			earn.SetVaultRecord(c, types.NewVaultRecord(hardDenom, sdk.NewDec(8)))
		}},
		{"excess HARD shares", "insufficient HARD", 0, func(c sdk.Context, _ *testBank) {
			earn.SetVaultRecord(c, types.NewVaultRecord(hardDenom, sdk.NewDec(6)))
		}},
		{"no Savings backing", "invalid Savings backing", 0, func(c sdk.Context, _ *testBank) {
			p := earn.GetParams(c)
			p.AllowedVaults = append(p.AllowedVaults, types.AllowedVault{
				Denom: "busd", Strategies: types.StrategyTypes{types.STRATEGY_TYPE_SAVINGS},
			})
			earn.SetParams(c, p)
			earn.SetVaultRecord(c, types.NewVaultRecord("busd", sdk.OneDec()))
		}},
		{"ambiguous strategy", "invalid Earn configuration", 0, func(c sdk.Context, _ *testBank) {
			params, found := a.GetParamsKeeper().GetSubspace(types.ModuleName)
			require.True(t, found)
			allowed := earn.GetAllowedVaults(c)
			allowed[0].Strategies = append(allowed[0].Strategies, types.STRATEGY_TYPE_SAVINGS)
			params.Set(c, types.KeyAllowedVaults, allowed)
		}},
		{"no strategy", "missing strategy", 0, func(c sdk.Context, _ *testBank) {
			earn.SetParams(c, types.DefaultParams())
		}},
		{"no HARD backing", "invalid HARD backing", 0, func(c sdk.Context, _ *testBank) {
			a.GetHardKeeper().DeleteDeposit(c, hard.Deposit{Depositor: module})
		}},
		{"malformed HARD deposit", "decode Earn HARD", 0, func(c sdk.Context, _ *testBank) {
			c.KVStore(a.GetKVStoreKey(hard.StoreKey)).Set(slices.Concat(hard.DepositsKeyPrefix, module.Bytes()), []byte{0xff})
		}},
		{"wrong HARD depositor", "invalid Earn HARD", 0, func(c sdk.Context, _ *testBank) {
			d, _ := a.GetHardKeeper().GetDeposit(c, module)
			d.Depositor = address(2)
			c.KVStore(a.GetKVStoreKey(hard.StoreKey)).Set(slices.Concat(hard.DepositsKeyPrefix, module.Bytes()),
				a.AppCodec().MustMarshal(&d))
		}},
		{"zero HARD factor", "invalid HARD interest factor", 0, func(c sdk.Context, _ *testBank) {
			d, _ := a.GetHardKeeper().GetDeposit(c, module)
			d.Index[0].Value = sdk.ZeroDec()
			a.GetHardKeeper().SetDeposit(c, d)
		}},
		{"duplicate HARD factor", "invalid Earn HARD deposit", 0, func(c sdk.Context, _ *testBank) {
			d, _ := a.GetHardKeeper().GetDeposit(c, module)
			d.Index = append(d.Index, d.Index[0])
			a.GetHardKeeper().SetDeposit(c, d)
		}},
		{"unassigned HARD deposit", "unmatched Earn HARD", 0, func(c sdk.Context, _ *testBank) {
			d, _ := a.GetHardKeeper().GetDeposit(c, module)
			d.Amount = d.Amount.Add(amount("bnb", 1))
			d.Index = append(d.Index, hard.NewSupplyInterestFactor("bnb", sdk.OneDec()))
			a.GetHardKeeper().SetDeposit(c, d)
		}},
		{"missing Earn", "earn module account", 0, func(c sdk.Context, _ *testBank) { removeOwner(c, module) }},
		{"missing Savings", "savings module account", 0, func(c sdk.Context, _ *testBank) {
			removeOwner(c, ak.GetModuleAddress(savings.ModuleName))
		}},
		{"missing zero", "missing owner", 0, func(c sdk.Context, _ *testBank) { removeOwner(c, address(2)) }},
		{"blocked zero", "blocked owner", 0, func(_ sdk.Context, b *testBank) { b.blocked = address(2) }},
		{"blocked direct", "blocked owner", 0, func(_ sdk.Context, b *testBank) { b.blocked = address(4) }},
		{"mismatched owner", "mismatched owner", 0, func(c sdk.Context, _ *testBank) {
			store := c.KVStore(a.GetKVStoreKey(auth.StoreKey))
			store.Set(auth.AddressStoreKey(address(2)), store.Get(auth.AddressStoreKey(address(1))))
		}},
		{"missing direct", "missing owner", 0, func(c sdk.Context, _ *testBank) { removeOwner(c, address(4)) }},
		{"module shareholder", "module owner", 0, func(c sdk.Context, _ *testBank) {
			r, _ := earn.GetVaultShareRecord(c, address(2))
			earn.DeleteVaultShareRecord(c, address(2))
			earn.SetVaultShareRecord(c, types.NewVaultShareRecord(community, r.Shares))
		}},
		{"module direct", "module owner", 0, func(c sdk.Context, _ *testBank) {
			k := a.GetSavingsKeeper()
			d, _ := k.GetDeposit(c, address(4))
			k.DeleteDeposit(c, d)
			k.SetDeposit(c, savings.NewDeposit(community, d.Amount))
		}},
		{"failed direct send", "injected", 4, failSend},
		{"failed second position", "injected", 2, failSend},
		{"supply changed", "supply of bnb changed", 5, func(_ sdk.Context, b *testBank) {
			b.after = func(c sdk.Context) error {
				removeSupply(c)
				return nil
			}
		}},
		{"wrong payment", "unexpected bnb payment", 5, func(_ sdk.Context, b *testBank) {
			b.after = func(c sdk.Context) error {
				return a.GetBankKeeper().SendCoinsFromAccountToModule(c, address(4), savings.ModuleName,
					sdk.NewCoins(amount("bnb", 1)))
			}
		}},
		{"wrong Savings balance", "remaining Savings balance", 5, func(_ sdk.Context, b *testBank) {
			b.after = func(c sdk.Context) error {
				return a.GetBankKeeper().SendCoinsFromAccountToModule(c, address(3), savings.ModuleName,
					sdk.NewCoins(amount("ukava", 1)))
			}
		}},
		{"lost HARD deposit", "HARD deposit", 5, func(_ sdk.Context, b *testBank) {
			b.after = func(c sdk.Context) error {
				a.GetHardKeeper().DeleteDeposit(c, hard.Deposit{Depositor: module})
				return nil
			}
		}},
		{"lost HARD vault", "remaining Earn records", 5, func(_ sdk.Context, b *testBank) {
			b.after = func(c sdk.Context) error {
				earn.DeleteVaultRecord(c, hardDenom)
				return nil
			}
		}},
		{"stray deposit", "remaining Savings records", 5, func(_ sdk.Context, b *testBank) {
			b.after = func(c sdk.Context) error {
				c.KVStore(a.GetKVStoreKey(savings.StoreKey)).Set([]byte{3}, []byte{1})
				return nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := parent.CacheContext()
			s := savingsSettlement(a)
			b := &testBank{BankKeeper: s.Bank, at: tc.sends}
			s.Bank = b
			tc.change(c, b)
			c.EventManager().EmitEvent(sdk.NewEvent("earlier"))
			before := snapshot(a, c)
			events := slices.Clone(c.EventManager().Events())
			require.ErrorContains(t, s.Settle(c), tc.want)
			require.Equal(t, tc.sends, b.sends)
			require.Equal(t, before, snapshot(a, c))
			require.Equal(t, events, c.EventManager().Events())
		})
	}
}
