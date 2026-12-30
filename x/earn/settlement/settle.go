package settlement

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cosmos/cosmos-sdk/codec"
	storetypes "github.com/cosmos/cosmos-sdk/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/kava-labs/kava/x/earn/types"
	hard "github.com/kava-labs/kava/x/hard/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

const (
	EventPositionSettled = "earn_position_settled"
	EventVaultSettled    = "earn_vault_settled"
	EventDepositSettled  = "savings_deposit_settled"
)

// VaultKeeper resolves the current strategy, including the shared bKAVA configuration.
type VaultKeeper interface {
	GetAllowedVaults(sdk.Context) types.AllowedVaults
	GetAllowedVault(sdk.Context, string) (types.AllowedVault, bool)
}

// AccountKeeper reads existing accounts without creating any.
type AccountKeeper interface {
	GetAccount(sdk.Context, sdk.AccAddress) auth.AccountI
	GetModuleAddress(string) sdk.AccAddress
	GetModulePermissions() map[string]auth.PermissionsForAddress
}

// BankKeeper only needs to return existing coins from Savings.
type BankKeeper interface {
	GetAllBalances(sdk.Context, sdk.AccAddress) sdk.Coins
	GetBalance(sdk.Context, sdk.AccAddress, string) sdk.Coin
	SpendableCoins(sdk.Context, sdk.AccAddress) sdk.Coins
	GetSupply(sdk.Context, string) sdk.Coin
	BlockedAddr(sdk.AccAddress) bool
	SendCoinsFromModuleToAccount(sdk.Context, string, sdk.AccAddress, sdk.Coins) error
}

// SavingsSettlement returns Savings custody directly to Earn shareholders
// and direct depositors. The HARD store is read only.
type SavingsSettlement struct {
	EarnKey, SavingsKey, HardKey storetypes.StoreKey
	Codec                        codec.BinaryCodec
	Vaults                       VaultKeeper
	Accounts                     AccountKeeper
	Bank                         BankKeeper
}

// Settle requires an exact inventory of the bKAVA held for Earn without
// matching vaults. Leave that deposit in place pending a separate decision.
// The caller must close token voting and settle Swap before calling Settle.
func (s SavingsSettlement) Settle(ctx sdk.Context, retained sdk.Coins) error {
	ctx, commit := ctx.CacheContext()
	if err := checkRetained(retained); err != nil {
		return err
	}
	sender := auth.NewModuleAddress(savings.ModuleAccountName)
	earn := auth.NewModuleAddress(types.ModuleAccountName)
	balances := s.Bank.GetAllBalances(ctx, sender)
	saved, direct, err := s.deposits(ctx, balances, earn)
	if err != nil {
		return err
	}
	hardKey := slices.Concat(hard.DepositsKeyPrefix, earn.Bytes())
	raw := ctx.KVStore(s.HardKey).Get(hardKey)
	lent, err := s.hardDeposit(raw, earn)
	if err != nil {
		return err
	}
	plan, err := s.planVaults(ctx, saved, lent, retained)
	if err != nil {
		return err
	}
	plan.direct = direct
	earnBalance := s.Bank.GetAllBalances(ctx, earn)
	if !saved.Empty() || !lent.Empty() || !earnBalance.Empty() {
		if err := s.checkModule(ctx, types.ModuleAccountName, earn); err != nil {
			return err
		}
	}
	supply, err := s.checkSupply(ctx, sender, balances)
	if err != nil {
		return err
	}
	if len(plan.vaults) == 0 && len(direct) == 0 {
		return nil
	}
	if err := s.checkOwners(ctx, plan); err != nil {
		return err
	}
	if err := s.apply(ctx, plan, sender, earn, retained); err != nil {
		return err
	}
	if !sameCoins(s.Bank.GetAllBalances(ctx, sender), retained) {
		return fmt.Errorf("unexpected remaining Savings balance")
	}
	if !sameCoins(s.Bank.GetAllBalances(ctx, earn), earnBalance) ||
		!bytes.Equal(raw, ctx.KVStore(s.HardKey).Get(hardKey)) {
		return fmt.Errorf("unexpected change to Earn balance or HARD deposit")
	}
	for _, coin := range supply {
		if !s.Bank.GetSupply(ctx, coin.Denom).IsEqual(coin) {
			return fmt.Errorf("supply of %s changed", coin.Denom)
		}
	}
	commit()
	return nil
}

// Both inventories are in denomination order. SDK Coins.IsEqual panics
// on different denominations in lists of the same length.
func sameCoins(a, b sdk.Coins) bool {
	return slices.EqualFunc(a, b, func(x, y sdk.Coin) bool {
		return x.Denom == y.Denom && x.Amount.Equal(y.Amount)
	})
}

func canonicalBKAVA(denom string) bool {
	val, err := liquid.ParseLiquidStakingTokenDenom(denom)
	return err == nil && denom == liquid.GetLiquidStakingTokenDenom(liquid.DefaultDerivativeDenom, val)
}

func checkRetained(retained sdk.Coins) error {
	if slices.ContainsFunc(retained, missingAmount) || !retained.IsValid() {
		return fmt.Errorf("invalid retained Savings inventory")
	}
	for _, c := range retained {
		if !canonicalBKAVA(c.Denom) {
			return fmt.Errorf("invalid retained bKAVA denomination %s", c.Denom)
		}
	}
	return nil
}

func (s SavingsSettlement) checkSupply(ctx sdk.Context, sender sdk.AccAddress, balances sdk.Coins) (sdk.Coins, error) {
	if err := s.checkModule(ctx, savings.ModuleAccountName, sender); err != nil {
		return nil, err
	}
	if !sameCoins(s.Bank.SpendableCoins(ctx, sender), balances) {
		return nil, fmt.Errorf("savings balance is not fully spendable")
	}
	supply := make(sdk.Coins, len(balances))
	for i, coin := range balances {
		if strings.HasPrefix(coin.Denom, liquid.DefaultDerivativeDenom+liquid.DenomSeparator) && !canonicalBKAVA(coin.Denom) {
			return nil, fmt.Errorf("invalid bKAVA denomination %s", coin.Denom)
		}
		supply[i] = s.Bank.GetSupply(ctx, coin.Denom)
		if supply[i].IsLT(coin) {
			return nil, fmt.Errorf("savings balance %s exceeds supply %s", coin, supply[i])
		}
	}
	return supply, nil
}

func (s SavingsSettlement) checkModule(ctx sdk.Context, name string, addr sdk.AccAddress) error {
	acc, ok := s.Accounts.GetAccount(ctx, addr).(*auth.ModuleAccount)
	if !ok || acc == nil || acc.Name != name || acc.Validate() != nil || len(acc.Permissions) != 0 ||
		!addr.Equals(s.Accounts.GetModuleAddress(name)) {
		return fmt.Errorf("missing or invalid %s module account", name)
	}
	return nil
}

// Bank permits some module addresses and can create absent accounts.
// Check even zero returns before paying anyone.
func (s SavingsSettlement) checkOwners(ctx sdk.Context, plan savingsPlan) error {
	modules := make(map[string]bool)
	for _, perm := range s.Accounts.GetModulePermissions() {
		modules[string(perm.GetAddress())] = true
	}
	check := func(addr sdk.AccAddress) error {
		acc := s.Accounts.GetAccount(ctx, addr)
		_, module := acc.(auth.ModuleAccountI)
		switch {
		case acc == nil:
			return fmt.Errorf("missing owner %s", addr)
		case module || modules[string(addr)]:
			return fmt.Errorf("module owner %s", addr)
		case s.Bank.BlockedAddr(addr):
			return fmt.Errorf("blocked owner %s", addr)
		case !addr.Equals(acc.GetAddress()):
			return fmt.Errorf("mismatched owner %s", addr)
		}
		return nil
	}
	for _, v := range plan.vaults {
		for _, row := range v.rows {
			if err := check(row.Owner); err != nil {
				return fmt.Errorf("vault %s: %w", v.assets.Denom, err)
			}
		}
	}
	for _, d := range plan.direct {
		if err := check(d.Depositor); err != nil {
			return fmt.Errorf("direct Savings: %w", err)
		}
	}
	return nil
}

func savingsKey(addr sdk.AccAddress) []byte {
	return slices.Concat(savings.DepositsKeyPrefix, addr.Bytes())
}

func (s SavingsSettlement) pay(ctx sdk.Context, owner sdk.AccAddress, coins sdk.Coins) error {
	before := make(sdk.Coins, len(coins))
	for i, coin := range coins {
		before[i] = s.Bank.GetBalance(ctx, owner, coin.Denom)
	}
	if err := s.Bank.SendCoinsFromModuleToAccount(ctx, savings.ModuleAccountName, owner, coins); err != nil {
		return fmt.Errorf("pay %s: %w", owner, err)
	}
	for i, coin := range coins {
		after := s.Bank.GetBalance(ctx, owner, coin.Denom)
		if !after.Amount.Sub(before[i].Amount).Equal(coin.Amount) {
			return fmt.Errorf("unexpected %s payment to %s", coin.Denom, owner)
		}
	}
	return nil
}

func (s SavingsSettlement) payVaults(ctx sdk.Context, vaults []vaultReturn, sender, earn sdk.AccAddress) error {
	for _, v := range vaults {
		for _, row := range v.rows {
			if row.Amount.IsPositive() {
				if err := s.pay(ctx, row.Owner, sdk.NewCoins(row.Amount)); err != nil {
					return err
				}
			}
			ctx.EventManager().EmitEvent(sdk.NewEvent(EventPositionSettled,
				sdk.NewAttribute(types.AttributeKeyOwner, row.Owner.String()),
				sdk.NewAttribute(types.AttributeKeyShares, row.Shares.Amount.String()),
				sdk.NewAttribute(sdk.AttributeKeyAmount, row.Amount.String()),
			))
		}
		ctx.EventManager().EmitEvent(sdk.NewEvent(EventVaultSettled,
			sdk.NewAttribute(sdk.AttributeKeySender, sender.String()),
			sdk.NewAttribute(savings.AttributeKeyDepositor, earn.String()),
			sdk.NewAttribute("assets", v.assets.String()),
			sdk.NewAttribute("total_shares", v.vault.TotalShares.Amount.String()),
			sdk.NewAttribute("positions", strconv.Itoa(len(v.rows))),
		))
	}
	return nil
}

func (s SavingsSettlement) apply(
	ctx sdk.Context, p savingsPlan, sender, earn sdk.AccAddress, retained sdk.Coins,
) error {
	if err := s.payVaults(ctx, p.vaults, sender, earn); err != nil {
		return err
	}
	store := ctx.KVStore(s.EarnKey)
	for _, key := range p.changed {
		if value, keep := p.remaining[string(key)]; keep {
			store.Set(key, value)
		} else {
			store.Delete(key)
		}
	}
	deposits := ctx.KVStore(s.SavingsKey)
	for _, d := range p.direct {
		if err := s.pay(ctx, d.Depositor, d.Amount); err != nil {
			return err
		}
		deposits.Delete(savingsKey(d.Depositor))
		ctx.EventManager().EmitEvent(sdk.NewEvent(EventDepositSettled,
			sdk.NewAttribute(sdk.AttributeKeySender, sender.String()),
			sdk.NewAttribute(savings.AttributeKeyDepositor, d.Depositor.String()),
			sdk.NewAttribute(sdk.AttributeKeyAmount, d.Amount.String()),
		))
	}

	remaining := make(map[string][]byte)
	key := savingsKey(earn)
	if !retained.Empty() {
		d := savings.NewDeposit(earn, retained)
		value := s.Codec.MustMarshal(&d)
		remaining[string(key)] = value
		if len(p.vaults) > 0 {
			deposits.Set(key, value)
		}
	} else if len(p.vaults) > 0 {
		deposits.Delete(key)
	}
	if err := checkRecords(store, p.remaining); err != nil {
		return fmt.Errorf("remaining Earn records: %w", err)
	}
	if err := checkRecords(deposits, remaining); err != nil {
		return fmt.Errorf("remaining Savings records: %w", err)
	}
	return nil
}

func checkRecords(store sdk.KVStore, expected map[string][]byte) error {
	it := store.Iterator(nil, nil)
	defer it.Close()
	n := 0
	for ; it.Valid(); it.Next() {
		if want, ok := expected[string(it.Key())]; !ok || !bytes.Equal(it.Value(), want) {
			return fmt.Errorf("unexpected record at %X", it.Key())
		}
		n++
	}
	if n != len(expected) {
		return fmt.Errorf("expected %d records, found %d", len(expected), n)
	}
	return nil
}
