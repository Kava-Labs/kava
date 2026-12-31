package app

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"hash"
	"maps"
	"math/big"
	"slices"
	"testing"

	sdkmath "cosmossdk.io/math"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/store/prefix"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/auth/vesting/exported"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/kava-labs/kava/x/earn/settlement"
	earn "github.com/kava-labs/kava/x/earn/types"
	hard "github.com/kava-labs/kava/x/hard/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

// Savings holds direct deposits and one deposit for Earn. The latter backs
// Savings vaults. Neither Earn's own bank balance nor its HARD supply is part
// of that deposit.
type earnInventory struct {
	bank, direct, saved, unmatched sdk.Coins
	earnBank, hardSupply           sdk.Coins
	vaults                         map[string]*earnVault
	allocations                    map[string][]settlement.Allocation
	recipients                     map[string]earnRecipient
	ownerDigest                    []byte
}

type earnVault struct {
	strategy earn.StrategyType
	shares   sdk.Dec
	owners   int
	floored  sdkmath.Int // Savings only. HARD recovery is unknown.
}

type earnRecipient struct {
	module                    string
	blocked, missing, vesting bool
}

func (inv *earnInventory) recordRecipient(app *App, ctx sdk.Context, addr sdk.AccAddress) {
	key := string(addr)
	if _, ok := inv.recipients[key]; ok {
		return
	}
	acc := app.accountKeeper.GetAccount(ctx, addr)
	_, vesting := acc.(exported.VestingAccount)
	r := earnRecipient{blocked: app.bankKeeper.BlockedAddr(addr), missing: acc == nil, vesting: vesting}
	if mod, ok := acc.(auth.ModuleAccountI); ok {
		r.module = mod.GetName()
	}
	inv.recipients[key] = r
}

// The SDK validates positive coins by reading their amounts. A missing
// protobuf amount must be rejected before that comparison.
func missingCoinAmount(coin sdk.Coin) bool { return coin.Amount.IsNil() }

func readEarnCustody(app *App, ctx sdk.Context) (earnInventory, error) {
	ctx, _ = ctx.CacheContext()
	saver := app.accountKeeper.GetModuleAddress(savings.ModuleName)
	depositor := app.accountKeeper.GetModuleAddress(earn.ModuleName)
	inv := earnInventory{
		bank:        app.bankKeeper.GetAllBalances(ctx, saver),
		earnBank:    app.bankKeeper.GetAllBalances(ctx, depositor),
		vaults:      make(map[string]*earnVault),
		allocations: make(map[string][]settlement.Allocation),
		recipients:  make(map[string]earnRecipient),
	}
	// GetModuleAccount would create a missing account. Earn may never
	// have been used on an empty chain.
	account, ok := app.accountKeeper.GetAccount(ctx, saver).(auth.ModuleAccountI)
	if !ok || account.GetName() != savings.ModuleName {
		return earnInventory{}, fmt.Errorf("missing Savings module account")
	}
	digest := sha256.New()
	if err := inv.readSavings(app, ctx, depositor, digest); err != nil {
		return earnInventory{}, err
	}
	// Read the stored position without accruing interest or treating a
	// quote as recovered assets.
	store := prefix.NewStore(ctx.KVStore(app.keys[hard.StoreKey]), hard.DepositsKeyPrefix)
	if bz := store.Get(depositor); bz != nil {
		var d hard.Deposit
		if err := app.appCodec.Unmarshal(bz, &d); err != nil {
			return earnInventory{}, fmt.Errorf("Earn HARD deposit: %w", err)
		}
		missingIndex := slices.ContainsFunc(d.Index, func(f hard.SupplyInterestFactor) bool { return f.Value.IsNil() })
		if !bytes.Equal(d.Depositor, depositor) || d.Amount.Empty() || slices.ContainsFunc(d.Amount, missingCoinAmount) ||
			missingIndex || len(d.Index) != len(d.Amount) || d.Validate() != nil {
			return earnInventory{}, fmt.Errorf("invalid Earn HARD deposit")
		}
		for _, coin := range d.Amount {
			index, found := d.Index.GetInterestFactor(coin.Denom)
			if !found || index.LT(sdk.OneDec()) {
				return earnInventory{}, fmt.Errorf("invalid HARD interest factor for %s", coin.Denom)
			}
			if inv.saved.AmountOf(coin.Denom).IsPositive() {
				return earnInventory{}, fmt.Errorf("conflicting Earn backing for %s", coin.Denom)
			}
		}
		inv.hardSupply = d.Amount
	}
	if !inv.saved.Empty() || !inv.hardSupply.Empty() {
		acc, ok := app.accountKeeper.GetAccount(ctx, depositor).(auth.ModuleAccountI)
		if !ok || acc.GetName() != earn.ModuleName {
			return earnInventory{}, fmt.Errorf("missing Earn module account")
		}
	}
	if err := inv.readVaults(app, ctx); err != nil {
		return earnInventory{}, err
	}
	if err := inv.readShares(app, ctx, digest); err != nil {
		return earnInventory{}, err
	}
	inv.ownerDigest = digest.Sum(nil)
	return inv, nil
}

// Check the actual keys as well as the values. Aggregate totals alone
// cannot detect a position stored under another depositor's key.
func (inv *earnInventory) readSavings(app *App, ctx sdk.Context, depositor sdk.AccAddress, digest hash.Hash) error {
	store := prefix.NewStore(ctx.KVStore(app.keys[savings.StoreKey]), savings.DepositsKeyPrefix)
	it := store.Iterator(nil, nil)
	defer it.Close()
	unassigned := inv.bank
	for ; it.Valid(); it.Next() {
		var d savings.Deposit
		if err := app.appCodec.Unmarshal(it.Value(), &d); err != nil {
			return fmt.Errorf("Savings deposit: %w", err)
		}
		if !bytes.Equal(it.Key(), d.Depositor) || sdk.VerifyAddressFormat(d.Depositor) != nil ||
			d.Amount.Empty() || slices.ContainsFunc(d.Amount, missingCoinAmount) || d.Validate() != nil {
			return fmt.Errorf("invalid Savings deposit at %x", it.Key())
		}
		var short bool
		unassigned, short = unassigned.SafeSub(d.Amount...)
		if short {
			return fmt.Errorf("insufficient Savings custody for %x", it.Key())
		}
		if d.Depositor.Equals(depositor) {
			inv.saved = d.Amount
			continue
		}
		inv.recordRecipient(app, ctx, d.Depositor)
		inv.direct = inv.direct.Add(d.Amount...)
		fmt.Fprintf(digest, "direct %x %s\n", it.Key(), d.Amount)
	}
	if !unassigned.Empty() {
		return fmt.Errorf("unassigned Savings balance: %s", unassigned)
	}
	return nil
}

func (inv *earnInventory) readVaults(app *App, ctx sdk.Context) error {
	if err := app.earnKeeper.GetAllowedVaults(ctx).Validate(); err != nil {
		return fmt.Errorf("Earn configuration: %w", err)
	}
	store := prefix.NewStore(ctx.KVStore(app.keys[earn.StoreKey]), earn.VaultRecordKeyPrefix)
	it := store.Iterator(nil, nil)
	defer it.Close()
	remaining := map[earn.StrategyType]sdk.Coins{
		earn.STRATEGY_TYPE_SAVINGS: inv.saved,
		earn.STRATEGY_TYPE_HARD:    inv.hardSupply,
	}
	for ; it.Valid(); it.Next() {
		var v earn.VaultRecord
		if err := app.appCodec.Unmarshal(it.Value(), &v); err != nil {
			return fmt.Errorf("Earn vault: %w", err)
		}
		denom := v.TotalShares.Denom
		if !bytes.Equal(it.Key(), earn.VaultKey(denom)) || v.Validate() != nil || !v.TotalShares.IsPositive() {
			return fmt.Errorf("invalid Earn vault at %q", it.Key())
		}
		allowed, ok := app.earnKeeper.GetAllowedVault(ctx, denom)
		if !ok {
			return fmt.Errorf("missing strategy for %s", denom)
		}
		strategy := allowed.Strategies[0]
		amount := remaining[strategy].AmountOf(denom)
		if amount.IsZero() {
			return fmt.Errorf("missing %s backing for %s", strategy, denom)
		}
		remaining[strategy] = remaining[strategy].Sub(sdk.NewCoin(denom, amount))
		inv.vaults[denom] = &earnVault{strategy: strategy, shares: v.TotalShares.Amount, floored: sdk.ZeroInt()}
	}
	for _, coin := range remaining[earn.STRATEGY_TYPE_HARD] {
		config, ok := app.earnKeeper.GetAllowedVault(ctx, coin.Denom)
		if !ok || !config.IsStrategyAllowed(earn.STRATEGY_TYPE_HARD) {
			return fmt.Errorf("unmatched Earn HARD deposit: %s", coin)
		}
	}
	inv.unmatched = remaining[earn.STRATEGY_TYPE_SAVINGS]
	return nil
}

func (inv *earnInventory) readShares(app *App, ctx sdk.Context, digest hash.Hash) error {
	store := prefix.NewStore(ctx.KVStore(app.keys[earn.StoreKey]), earn.VaultShareRecordKeyPrefix)
	it := store.Iterator(nil, nil)
	defer it.Close()
	remaining := make(map[string]sdk.Dec)
	positions := make(map[string][]settlement.Position)
	for denom, v := range inv.vaults {
		remaining[denom] = v.shares
	}
	for ; it.Valid(); it.Next() {
		var r earn.VaultShareRecord
		if err := app.appCodec.Unmarshal(it.Value(), &r); err != nil {
			return fmt.Errorf("Earn owner: %w", err)
		}
		missingShares := slices.ContainsFunc(r.Shares, func(s earn.VaultShare) bool { return s.Amount.IsNil() })
		if !bytes.Equal(it.Key(), earn.DepositorVaultSharesKey(r.Depositor)) || sdk.VerifyAddressFormat(r.Depositor) != nil ||
			len(r.Shares) == 0 || missingShares || r.Validate() != nil {
			return fmt.Errorf("invalid Earn owner at %x", it.Key())
		}
		inv.recordRecipient(app, ctx, r.Depositor)
		for _, s := range r.Shares {
			v := inv.vaults[s.Denom]
			if v == nil || s.Amount.GT(remaining[s.Denom]) {
				return fmt.Errorf("owner shares exceed vault supply for %s", s.Denom)
			}
			remaining[s.Denom] = remaining[s.Denom].Sub(s.Amount)
			v.owners++
			// Include each owner's floor, including zero. A change of owner
			// or a mispriced position can leave a vault's totals unchanged.
			quote := "deferred"
			if v.strategy == earn.STRATEGY_TYPE_SAVINGS {
				positions[s.Denom] = append(positions[s.Denom], settlement.Position{Owner: r.Depositor, Shares: s})
				value := floorVaultAssets(inv.saved.AmountOf(s.Denom), s.Amount, v.shares)
				v.floored = v.floored.Add(value)
				quote = value.String()
			}
			fmt.Fprintf(digest, "earn %x %s %s %s\n", it.Key(), s.Denom, s.Amount, quote)
		}
	}
	for _, denom := range slices.Sorted(maps.Keys(remaining)) {
		if !remaining[denom].IsZero() {
			return fmt.Errorf("unowned Earn shares for %s: %s", denom, remaining[denom])
		}
		if inv.vaults[denom].strategy == earn.STRATEGY_TYPE_SAVINGS {
			if err := inv.allocateVault(denom, positions[denom]); err != nil {
				return err
			}
		}
	}
	return nil
}

// Price every position against the same opening assets. Share counts
// have the same scale and their product with assets may exceed 256 bits.
func floorVaultAssets(assets sdkmath.Int, shares, total sdk.Dec) sdkmath.Int {
	product := new(big.Int).Mul(assets.BigInt(), shares.BigInt())
	return sdkmath.NewIntFromBigInt(product.Quo(product, total.BigInt()))
}

func mustReadEarnCustody(t *testing.T, app *App, ctx sdk.Context) earnInventory {
	t.Helper()
	inv, err := readEarnCustody(app, ctx)
	require.NoError(t, err)
	return inv
}

func TestEarnCustody(t *testing.T) {
	const denom = "ukava"
	g := internalTestnetGenesis(t)
	withApp := newProtocolAppRunner(t, g.ChainID, MakeEncodingConfig())
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, g)
		ctx := nextProtocolBlock(t, app, &header, votes)
		empty := mustReadEarnCustody(t, app, ctx)
		require.Empty(t, empty.vaults)
		require.Empty(t, empty.bank)
		require.Empty(t, empty.recipients)

		alice := sdk.AccAddress(bytes.Repeat([]byte{1}, 20))
		bob := sdk.AccAddress(bytes.Repeat([]byte{2}, 20))
		funds := TestApp{App: *app}
		lent := sdk.NewCoins(usdx(5_000_000))
		require.NoError(t, funds.FundAccount(ctx, alice, lent.Add(ukava(7))))
		seedEarnVaults(t, app, ctx, alice, sdk.NewCoins(ukava(7)), lent)

		// Two owners split seven base units. Their floors are five and one.
		// Alice also owns the HARD position and has direct Savings deposits.
		app.earnKeeper.SetVaultRecord(ctx, earn.NewVaultRecord(denom, sdk.NewDec(3)))
		setShares := func(c sdk.Context, a, b string) {
			aliceShares := earn.NewVaultShares(
				earn.NewVaultShare(denom, sdk.MustNewDecFromStr(a)),
				earn.NewVaultShare("usdx", sdk.NewDec(5_000_000)),
			)
			bobShares := earn.NewVaultShares(earn.NewVaultShare(denom, sdk.MustNewDecFromStr(b)))
			app.earnKeeper.SetVaultShareRecord(c, earn.NewVaultShareRecord(alice, aliceShares))
			app.earnKeeper.SetVaultShareRecord(c, earn.NewVaultShareRecord(bob, bobShares))
		}
		setShares(ctx, "2.5", "0.5")
		direct := sdk.NewCoins(ukava(4), usdx(3))
		app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(alice, direct))
		// The BNB Savings balance has no vault. Earn's own ukava cannot back shares.
		saved := sdk.NewCoins(ukava(7), bnb(2))
		addr := app.accountKeeper.GetModuleAddress(earn.ModuleName)
		app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(addr, saved))
		require.NoError(t, funds.FundModuleAccount(ctx, savings.ModuleName, direct.Add(bnb(2))))
		require.NoError(t, funds.FundModuleAccount(ctx, earn.ModuleName, sdk.NewCoins(ukava(13))))

		inv := mustReadEarnCustody(t, app, ctx)
		require.Equal(t, direct.Add(saved...), inv.bank)
		require.Equal(t, direct, inv.direct)
		require.Equal(t, saved, inv.saved)
		require.Equal(t, sdk.NewCoins(bnb(2)), inv.unmatched)
		require.Equal(t, sdk.NewCoins(ukava(13)), inv.earnBank)
		require.Equal(t, lent, inv.hardSupply)
		require.Len(t, inv.recipients, 2)
		require.Len(t, inv.vaults, 2)
		require.Equal(t, &earnVault{strategy: earn.STRATEGY_TYPE_SAVINGS, shares: sdk.NewDec(3),
			owners: 2, floored: sdk.NewInt(6)}, inv.vaults[denom])
		require.Equal(t, &earnVault{strategy: earn.STRATEGY_TYPE_HARD, shares: sdk.NewDec(5_000_000),
			owners: 1, floored: sdk.ZeroInt()}, inv.vaults["usdx"])
		// Only the seven saved units back these two positions. Exclude
		// direct deposits, unmatched BNB, idle Earn funds and HARD.
		require.Len(t, inv.allocations, 1)
		rows := inv.allocations[denom]
		require.Len(t, rows, 2)
		require.Equal(t, alice, rows[0].Owner)
		require.Equal(t, ukava(6), rows[0].Amount)
		require.Equal(t, bob, rows[1].Owner)
		require.Equal(t, ukava(1), rows[1].Amount)

		swapped, _ := ctx.CacheContext()
		setShares(swapped, "0.5", "2.5")
		other := mustReadEarnCustody(t, app, swapped)
		require.Equal(t, inv.vaults, other.vaults)
		require.NotEqual(t, inv.ownerDigest, other.ownerDigest)
		require.Equal(t, ukava(1), other.allocations[denom][0].Amount)
		require.Equal(t, ukava(6), other.allocations[denom][1].Amount)

		// A positive position with a zero floor still has an owner.
		setShares(swapped, "2.99", "0.01")
		tiny := mustReadEarnCustody(t, app, swapped)
		require.Equal(t, inv.vaults, tiny.vaults)
		require.NotEqual(t, inv.ownerDigest, tiny.ownerDigest)
		require.Equal(t, ukava(7), tiny.allocations[denom][0].Amount)
		require.Equal(t, bob, tiny.allocations[denom][1].Owner)
		require.True(t, tiny.allocations[denom][1].Amount.IsZero())
		require.Equal(t, inv, mustReadEarnCustody(t, app, ctx))
	})
}

func TestEarnCustodyRecipients(t *testing.T) {
	a := NewTestApp().InitializeFromGenesisStates()
	ctx := a.NewContext(false, tmproto.Header{Height: 2})
	community := a.accountKeeper.GetModuleAccount(ctx, "community").GetAddress()
	blocked := a.accountKeeper.GetModuleAccount(ctx, hard.ModuleName).GetAddress()
	missing := sdk.AccAddress(bytes.Repeat([]byte{42}, 20))
	holder := sdk.AccAddress(bytes.Repeat([]byte{43}, 20))
	acc := vesting.NewContinuousVestingAccount(auth.NewBaseAccountWithAddress(holder), sdk.NewCoins(ukava(1)), 1, 10)
	a.accountKeeper.SetAccount(ctx, acc)
	for _, addr := range []sdk.AccAddress{community, blocked, missing, holder} {
		a.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(addr, sdk.NewCoins(ukava(1))))
	}
	require.NoError(t, a.FundModuleAccount(ctx, savings.ModuleName, sdk.NewCoins(ukava(4))))
	inv := mustReadEarnCustody(t, &a.App, ctx)
	require.Equal(t, map[string]earnRecipient{
		string(community): {module: "community"},
		string(blocked):   {module: hard.ModuleName, blocked: true},
		string(missing):   {missing: true},
		string(holder):    {vesting: true},
	}, inv.recipients)
	require.Nil(t, a.accountKeeper.GetAccount(ctx, missing))
	require.Equal(t, acc, a.accountKeeper.GetAccount(ctx, holder))
}

func TestEarnCustodyWideAmounts(t *testing.T) {
	assets := sdkmath.NewIntWithDecimal(1, 50)
	total := sdk.NewDecFromInt(assets)
	want := assets.QuoRaw(2).SubRaw(1)
	halfLessOneAtom := total.QuoInt64(2).Sub(sdk.SmallestDec())
	require.Equal(t, want, floorVaultAssets(assets, halfLessOneAtom, total))
	require.Equal(t, assets, floorVaultAssets(assets, total, total))
}

func TestEarnCustodyChecks(t *testing.T) {
	const denom = "ukava"
	a := NewTestApp().InitializeFromGenesisStates()
	ctx := a.NewContext(false, tmproto.Header{Height: 2})
	addr := a.accountKeeper.GetModuleAccount(ctx, earn.ModuleName).GetAddress()
	owner := sdk.AccAddress(bytes.Repeat([]byte{1}, 20))
	assets := sdk.NewCoins(ukava(3))
	require.NoError(t, a.FundModuleAccount(ctx, savings.ModuleName, assets))
	a.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(addr, assets))
	a.earnKeeper.SetParams(ctx, earn.NewParams(earn.AllowedVaults{
		{Denom: denom, Strategies: earn.StrategyTypes{earn.STRATEGY_TYPE_SAVINGS}},
	}))
	v := earn.NewVaultRecord(denom, sdk.NewDec(2))
	a.earnKeeper.SetVaultRecord(ctx, v)
	r := earn.NewVaultShareRecord(owner, earn.NewVaultShares(v.TotalShares))
	a.earnKeeper.SetVaultShareRecord(ctx, r)

	// An omitted numeric field decodes differently from an explicit zero.
	denomOnly := func(record []byte, field protowire.Number) []byte {
		msg := protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), denom)
		return protowire.AppendBytes(protowire.AppendTag(record, field, protowire.BytesType), msg)
	}
	for _, tc := range []struct {
		name, want string
		change     func(sdk.Context)
	}{
		{"consistent", "", func(sdk.Context) {}},
		{"no Savings account", "missing Savings module", func(c sdk.Context) {
			a.accountKeeper.RemoveAccount(c, a.accountKeeper.GetModuleAccount(c, savings.ModuleName))
		}},
		{"no Earn account", "missing Earn module", func(c sdk.Context) {
			a.accountKeeper.RemoveAccount(c, a.accountKeeper.GetModuleAccount(c, earn.ModuleName))
		}},
		{"short", "insufficient Savings custody", func(c sdk.Context) {
			a.savingsKeeper.SetDeposit(c, savings.NewDeposit(addr, sdk.NewCoins(ukava(4))))
		}},
		{"extra", "unassigned Savings balance", func(c sdk.Context) {
			a.savingsKeeper.SetDeposit(c, savings.NewDeposit(addr, sdk.NewCoins(ukava(2))))
		}},
		{"direct deposits cannot back a vault", "missing STRATEGY_TYPE_SAVINGS backing", func(c sdk.Context) {
			a.savingsKeeper.DeleteDeposit(c, savings.Deposit{Depositor: addr})
			a.savingsKeeper.SetDeposit(c, savings.NewDeposit(owner, assets))
		}},
		{"missing strategy", "missing strategy", func(c sdk.Context) {
			a.earnKeeper.SetParams(c, earn.Params{})
		}},
		{"wrong strategy", "missing STRATEGY_TYPE_HARD backing", func(c sdk.Context) {
			a.earnKeeper.SetParams(c, earn.NewParams(earn.AllowedVaults{
				{Denom: denom, Strategies: earn.StrategyTypes{earn.STRATEGY_TYPE_HARD}},
			}))
		}},
		{"HARD deposit without a vault", "unmatched Earn HARD deposit", func(c sdk.Context) {
			a.hardKeeper.SetDeposit(c, hard.NewDeposit(addr, sdk.NewCoins(usdx(1)),
				hard.SupplyInterestFactors{hard.NewSupplyInterestFactor("usdx", sdk.OneDec())}))
		}},
		{"unowned", "unowned Earn shares", func(c sdk.Context) {
			a.earnKeeper.DeleteVaultShareRecord(c, owner)
		}},
		{"zero supply", "invalid Earn vault", func(c sdk.Context) {
			a.earnKeeper.SetVaultRecord(c, earn.NewVaultRecord(denom, sdk.ZeroDec()))
		}},
		{"no vault", "exceed vault supply", func(c sdk.Context) {
			a.earnKeeper.DeleteVaultRecord(c, denom)
		}},
		{"excess shares", "exceed vault supply", func(c sdk.Context) {
			a.earnKeeper.SetVaultRecord(c, earn.NewVaultRecord(denom, sdk.OneDec()))
		}},
		{"misplaced deposit", "invalid Savings deposit", func(c sdk.Context) {
			store := prefix.NewStore(c.KVStore(a.keys[savings.StoreKey]), savings.DepositsKeyPrefix)
			store.Set(addr, a.appCodec.MustMarshal(&savings.Deposit{Depositor: owner, Amount: assets}))
		}},
		{"misplaced vault", "invalid Earn vault", func(c sdk.Context) {
			store := prefix.NewStore(c.KVStore(a.keys[earn.StoreKey]), earn.VaultRecordKeyPrefix)
			store.Set(earn.VaultKey("bnb"), a.appCodec.MustMarshal(&v))
		}},
		{"misplaced owner", "invalid Earn owner", func(c sdk.Context) {
			a.earnKeeper.DeleteVaultShareRecord(c, owner)
			store := prefix.NewStore(c.KVStore(a.keys[earn.StoreKey]), earn.VaultShareRecordKeyPrefix)
			store.Set(earn.DepositorVaultSharesKey(addr), a.appCodec.MustMarshal(&r))
		}},
		{"misplaced HARD deposit", "invalid Earn HARD deposit", func(c sdk.Context) {
			store := prefix.NewStore(c.KVStore(a.keys[hard.StoreKey]), hard.DepositsKeyPrefix)
			store.Set(addr, a.appCodec.MustMarshal(&hard.Deposit{Depositor: owner, Amount: assets}))
		}},
		{"missing coin amount", "invalid Savings deposit", func(c sdk.Context) {
			store := prefix.NewStore(c.KVStore(a.keys[savings.StoreKey]), savings.DepositsKeyPrefix)
			store.Set(addr, denomOnly(a.appCodec.MustMarshal(&savings.Deposit{Depositor: addr}), 2))
		}},
		{"missing HARD index value", "invalid Earn HARD deposit", func(c sdk.Context) {
			store := prefix.NewStore(c.KVStore(a.keys[hard.StoreKey]), hard.DepositsKeyPrefix)
			store.Set(addr, denomOnly(a.appCodec.MustMarshal(&hard.Deposit{Depositor: addr, Amount: assets}), 3))
		}},
		{"missing share amount", "invalid Earn owner", func(c sdk.Context) {
			store := prefix.NewStore(c.KVStore(a.keys[earn.StoreKey]), earn.VaultShareRecordKeyPrefix)
			store.Set(owner, denomOnly(a.appCodec.MustMarshal(&earn.VaultShareRecord{Depositor: owner}), 2))
		}},
		{"malformed deposit", "Savings deposit:", func(c sdk.Context) {
			store := prefix.NewStore(c.KVStore(a.keys[savings.StoreKey]), savings.DepositsKeyPrefix)
			store.Set(addr, []byte{0xff})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, _ := ctx.CacheContext()
			tc.change(before)
			probe, _ := before.CacheContext()
			_, err := readEarnCustody(&a.App, probe)
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
			require.Empty(t, probe.EventManager().Events())
			for name, key := range a.keys {
				left, right := sdk.DiffKVStores(before.KVStore(key), probe.KVStore(key), nil)
				require.Empty(t, left, name)
				require.Empty(t, right, name)
			}
		})
	}
}
