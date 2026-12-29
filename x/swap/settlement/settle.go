package settlement

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"

	"github.com/cosmos/cosmos-sdk/codec"
	storetypes "github.com/cosmos/cosmos-sdk/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/kava-labs/kava/x/swap/types"
)

// AccountKeeper provides read-only access to the existing accounts.
type AccountKeeper interface {
	GetAccount(sdk.Context, sdk.AccAddress) auth.AccountI
	GetModuleAddress(string) sdk.AccAddress
	GetModulePermissions() map[string]auth.PermissionsForAddress
}

// BankKeeper limits settlement to returning the module's existing balances.
type BankKeeper interface {
	GetAllBalances(sdk.Context, sdk.AccAddress) sdk.Coins
	SpendableCoins(sdk.Context, sdk.AccAddress) sdk.Coins
	GetSupply(sdk.Context, string) sdk.Coin
	BlockedAddr(sdk.AccAddress) bool
	SendCoinsFromModuleToAccount(sdk.Context, string, sdk.AccAddress, sdk.Coins) error
}

const (
	EventPositionSettled = "swap_position_settled"
	EventPoolSettled     = "swap_pool_settled"
)

type poolReturn struct {
	pool types.PoolRecord
	rows []Allocation
}

// SettlePools returns all Swap reserves and removes the corresponding pools
// and shares atomically. The caller must close token voting before settlement.
// Only upgrade rehearsals call this function until Swap is retired.
func SettlePools(
	ctx sdk.Context, key storetypes.StoreKey, cdc codec.BinaryCodec, accounts AccountKeeper, bank BankKeeper,
) error {
	ctx, commit := ctx.CacheContext()
	store := ctx.KVStore(key)
	sender := auth.NewModuleAddress(types.ModuleAccountName)
	balances := bank.GetAllBalances(ctx, sender)
	plans, err := planReturns(store, cdc, balances)
	if err != nil {
		return err
	}
	if len(plans) == 0 {
		return nil // The store and the module balance are both empty.
	}
	if err := checkAccounts(ctx, accounts, bank, sender, balances, plans); err != nil {
		return err
	}
	supply := make(sdk.Coins, len(balances))
	for i, coin := range balances {
		supply[i] = bank.GetSupply(ctx, coin.Denom)
		if supply[i].IsLT(coin) {
			return fmt.Errorf("swap balance %s exceeds supply %s", coin, supply[i])
		}
	}
	for _, plan := range plans {
		if err := plan.apply(ctx, store, bank, sender); err != nil {
			return err
		}
	}
	if err := checkClosed(ctx, store, bank, sender, supply); err != nil {
		return err
	}
	commit()
	return nil
}

// Read the entire v1 store before writing. Pool keys sort before share keys
// and within the pool prefix the keys are the pool IDs in byte order.
func planReturns(store sdk.KVStore, cdc codec.BinaryCodec, balances sdk.Coins) ([]poolReturn, error) {
	var pools []types.PoolRecord
	shares := make(map[string]types.ShareRecords)
	it := store.Iterator(nil, nil)
	defer it.Close()
	for ; it.Valid(); it.Next() {
		key := it.Key()
		switch {
		case bytes.HasPrefix(key, types.PoolKeyPrefix):
			var pool types.PoolRecord
			if err := cdc.Unmarshal(it.Value(), &pool); err != nil {
				return nil, fmt.Errorf("swap pool key %X: %w", key, err)
			}
			if !bytes.Equal(key, slices.Concat(types.PoolKeyPrefix, types.PoolKey(pool.PoolID))) {
				return nil, fmt.Errorf("swap pool key %X does not match %q", key, pool.PoolID)
			}
			pools = append(pools, pool)
			shares[pool.PoolID] = nil
		case bytes.HasPrefix(key, types.DepositorPoolSharesPrefix):
			var s types.ShareRecord
			if err := cdc.Unmarshal(it.Value(), &s); err != nil {
				return nil, fmt.Errorf("swap share key %X: %w", key, err)
			}
			if !bytes.Equal(key, shareKey(s.Depositor, s.PoolID)) {
				return nil, fmt.Errorf("swap share key %X does not match owner and pool", key)
			}
			if _, found := shares[s.PoolID]; !found {
				return nil, fmt.Errorf("shares for missing swap pool %q", s.PoolID)
			}
			shares[s.PoolID] = append(shares[s.PoolID], s)
		default:
			return nil, fmt.Errorf("unexpected swap key %X", key)
		}
	}

	plans := make([]poolReturn, 0, len(pools))
	for _, pool := range pools {
		rows, err := AllocatePool(pool, shares[pool.PoolID])
		if err != nil {
			return nil, err
		}
		// Subtract from custody so even corrupt cross-pool totals cannot
		// overflow the SDK integer range during validation.
		left, short := balances.SafeSub(pool.Reserves()...)
		if short {
			return nil, fmt.Errorf("insufficient swap reserves for pool %s", pool.PoolID)
		}
		balances = left
		plans = append(plans, poolReturn{pool: pool, rows: rows})
	}
	if !balances.Empty() {
		return nil, fmt.Errorf("unassigned swap balance %s", balances)
	}
	return plans, nil
}

func shareKey(owner sdk.AccAddress, id string) []byte {
	return slices.Concat(types.DepositorPoolSharesPrefix, types.DepositorPoolSharesKey(owner, id))
}

func checkAccounts(
	ctx sdk.Context, accounts AccountKeeper, bank BankKeeper,
	sender sdk.AccAddress, balances sdk.Coins, plans []poolReturn,
) error {
	// GetModuleAccount would create a missing account.
	acc, ok := accounts.GetAccount(ctx, sender).(*auth.ModuleAccount)
	if !ok || acc == nil || acc.Name != types.ModuleAccountName || acc.Validate() != nil ||
		!sender.Equals(accounts.GetModuleAddress(types.ModuleAccountName)) {
		return fmt.Errorf("missing or invalid swap module account")
	}
	if !bank.SpendableCoins(ctx, sender).IsEqual(balances) {
		return fmt.Errorf("swap balance is not fully spendable")
	}

	// Some registered module addresses can receive ordinary bank sends.
	modules := make(map[string]bool)
	for _, perm := range accounts.GetModulePermissions() {
		modules[string(perm.GetAddress())] = true
	}
	for _, plan := range plans {
		for _, row := range plan.rows {
			owner := accounts.GetAccount(ctx, row.Owner)
			_, module := owner.(auth.ModuleAccountI)
			switch {
			case owner == nil:
				return fmt.Errorf("pool %s: missing owner %s", row.PoolID, row.Owner)
			case module || modules[string(row.Owner)]:
				return fmt.Errorf("pool %s: module owner %s", row.PoolID, row.Owner)
			case bank.BlockedAddr(row.Owner):
				return fmt.Errorf("pool %s: blocked owner %s", row.PoolID, row.Owner)
			case !owner.GetAddress().Equals(row.Owner):
				return fmt.Errorf("pool %s: mismatched owner %s", row.PoolID, row.Owner)
			}
		}
	}
	return nil
}

func (p poolReturn) apply(ctx sdk.Context, store sdk.KVStore, bank BankKeeper, sender sdk.AccAddress) error {
	for _, row := range p.rows {
		// NewCoins drops zeros. Retain the individual coins for the audit trail.
		amount := sdk.NewCoins(row.AmountA, row.AmountB)
		if !amount.Empty() {
			if err := bank.SendCoinsFromModuleToAccount(ctx, types.ModuleAccountName, row.Owner, amount); err != nil {
				return fmt.Errorf("pool %s: pay %s: %w", row.PoolID, row.Owner, err)
			}
		}
		store.Delete(shareKey(row.Owner, row.PoolID))
		ctx.EventManager().EmitEvent(sdk.NewEvent(EventPositionSettled,
			sdk.NewAttribute(types.AttributeKeyPoolID, row.PoolID),
			sdk.NewAttribute(types.AttributeKeyOwner, row.Owner.String()),
			sdk.NewAttribute(types.AttributeKeyShares, row.Shares.String()),
			sdk.NewAttribute("amount_a", row.AmountA.String()),
			sdk.NewAttribute("amount_b", row.AmountB.String()),
		))
	}
	store.Delete(slices.Concat(types.PoolKeyPrefix, types.PoolKey(p.pool.PoolID)))
	ctx.EventManager().EmitEvent(sdk.NewEvent(EventPoolSettled,
		sdk.NewAttribute(types.AttributeKeyPoolID, p.pool.PoolID),
		sdk.NewAttribute(sdk.AttributeKeySender, sender.String()),
		sdk.NewAttribute("reserve_a", p.pool.ReservesA.String()),
		sdk.NewAttribute("reserve_b", p.pool.ReservesB.String()),
		sdk.NewAttribute("total_shares", p.pool.TotalShares.String()),
		sdk.NewAttribute("positions", strconv.Itoa(len(p.rows))),
	))
	return nil
}

func checkClosed(ctx sdk.Context, store sdk.KVStore, bank BankKeeper, sender sdk.AccAddress, supply sdk.Coins) error {
	it := store.Iterator(nil, nil)
	defer it.Close()
	if it.Valid() {
		return fmt.Errorf("swap key %X remains after settlement", it.Key())
	}
	if left := bank.GetAllBalances(ctx, sender); !left.Empty() {
		return fmt.Errorf("swap balance remaining after settlement: %s", left)
	}
	for _, before := range supply {
		if !before.IsEqual(bank.GetSupply(ctx, before.Denom)) {
			return fmt.Errorf("supply of %s changed during swap settlement", before.Denom)
		}
	}
	return nil
}
