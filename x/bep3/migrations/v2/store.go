// Package v2 retires BEP3 after verifying that no claims or refunds remain.
package v2

import (
	"bytes"
	"fmt"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	v1 "github.com/kava-labs/kava/x/bep3/internal/v1"
	"github.com/kava-labs/kava/x/bep3/types"
)

const (
	// Version is the first consensus version without BEP3 swaps.
	Version = 2

	swapPrefix    = 0x00
	expiryPrefix  = 0x01
	historyPrefix = 0x02
	supplyPrefix  = 0x03
	timeKey       = 0x04

	historyBlocks  = 86400
	assetParamsKey = types.ModuleName + "/AssetParams"
)

// Inventory reports the v1 counters for local upgrade rehearsals. Current
// supply is a historical issuance counter, not the balance of any account.
type Inventory struct {
	Active    []string
	Current   sdk.Coins
	Completed int

	keys [][]byte
}

// CheckVersion prevents the SDK from initializing a missing module or
// skipping v1 obligations when the version map and the store disagree.
func CheckVersion(ctx sdk.Context, from uint64, store, params sdk.KVStore, ak types.AccountKeeper) error {
	switch from {
	case 1:
		return nil // The registered migration checks the full v1 inventory.
	case Version:
		// A repeated run is valid only after complete retirement.
		acc, err := moduleAccount(ctx, ak)
		if err != nil {
			return err
		}
		if len(acc.Permissions) != 0 {
			return fmt.Errorf("retired BEP3 account still has permissions")
		}
		if err := requireEmpty(store, nil); err != nil {
			return err
		}
		return requireEmpty(params, []byte(types.ModuleName+"/"))
	default:
		return fmt.Errorf("unexpected BEP3 consensus version %d", from)
	}
}

func requireEmpty(store sdk.KVStore, prefix []byte) error {
	it := sdk.KVStorePrefixIterator(store, prefix)
	found := it.Valid()
	if err := it.Close(); err != nil {
		return fmt.Errorf("close BEP3 iterator: %w", err)
	}
	if found {
		return fmt.Errorf("retired BEP3 still has state under %q", prefix)
	}
	return nil
}

func moduleAccount(ctx sdk.Context, ak types.AccountKeeper) (*authtypes.ModuleAccount, error) {
	// GetModuleAccount would silently create a missing module account.
	addr := authtypes.NewModuleAddress(types.ModuleName)
	acc, ok := ak.GetAccount(ctx, addr).(*authtypes.ModuleAccount)
	if !ok || acc == nil || acc.BaseAccount == nil || acc.GetName() != types.ModuleName {
		return nil, fmt.Errorf("missing or invalid BEP3 module account")
	}
	if err := acc.Validate(); err != nil {
		return nil, fmt.Errorf("invalid BEP3 module account: %w", err)
	}
	return acc, nil
}

// Migrate retires the old swap state and revokes both permissions. The
// module address remains blocked and any funds there stay in Bank.
func Migrate(ctx sdk.Context, store, params sdk.KVStore, amino *codec.LegacyAmino, ak types.AccountKeeper) error {
	acc, err := moduleAccount(ctx, ak)
	if err != nil {
		return err
	}
	for _, perm := range acc.GetPermissions() {
		if perm != authtypes.Minter && perm != authtypes.Burner {
			return fmt.Errorf("unexpected BEP3 permission %q", perm)
		}
	}
	inv, err := Inspect(ctx.BlockHeight(), store, params, amino)
	if err != nil {
		return fmt.Errorf("cannot retire BEP3: %w", err)
	}

	// All checks and iterators must finish before the first write.
	for _, key := range inv.keys {
		store.Delete(key)
	}
	params.Delete([]byte(assetParamsKey))
	if len(acc.Permissions) != 0 {
		acc.Permissions = nil
		ak.SetModuleAccount(ctx, acc)
	}
	return nil
}

// Inspect applies the same checks to historical snapshots and the upgrade
// state. An enabled asset alone creates no obligation. Both pending counters
// and all primary swaps are checked independently.
func Inspect(height int64, store, params sdk.KVStore, amino *codec.LegacyAmino) (Inventory, error) {
	var inv Inventory
	assets, err := readAssets(params, amino)
	if err != nil {
		return inv, err
	}
	denoms := make(map[string]bool, len(assets))
	for _, asset := range assets {
		if err := asset.Validate(); err != nil {
			return inv, fmt.Errorf("asset %q: %w", asset.Denom, err)
		}
		if denoms[asset.Denom] {
			return inv, fmt.Errorf("duplicate asset %q", asset.Denom)
		}
		denoms[asset.Denom] = true
		if asset.Active {
			inv.Active = append(inv.Active, asset.Denom)
		}
	}

	err = inv.scan(height, store, denoms)
	return inv, err
}

func (inv *Inventory) scan(height int64, store sdk.KVStore, denoms map[string]bool) (err error) {
	it := store.Iterator(nil, nil)
	defer func() {
		if closeErr := it.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close BEP3 iterator: %w", closeErr)
		}
	}()
	var supplies, history int
	var clock bool
	for ; it.Valid(); it.Next() {
		key := bytes.Clone(it.Key())
		if len(key) == 0 {
			return fmt.Errorf("empty BEP3 key")
		}
		switch key[0] {
		case swapPrefix:
			if err := checkSwap(height, store, denoms, key[1:], it.Value()); err != nil {
				return fmt.Errorf("swap %X: %w", key[1:], err)
			}
			inv.Completed++
		case expiryPrefix:
			return fmt.Errorf("outstanding or orphaned expiry index %X", key)
		case historyPrefix:
			// checkSwap verifies the exact key and value for each
			// completed swap. Any additional index must be an orphan.
			history++
		case supplyPrefix:
			if err := inv.readSupply(denoms, string(key[1:]), it.Value()); err != nil {
				return err
			}
			supplies++
		case timeKey:
			// v1 stored the time under a prefix and key of the same byte.
			if !bytes.Equal(key, []byte{timeKey, timeKey}) {
				return fmt.Errorf("invalid previous block time key %X", key)
			}
			var previous time.Time
			if err := previous.UnmarshalBinary(it.Value()); err != nil {
				return fmt.Errorf("invalid previous block time: %w", err)
			}
			clock = true
		default:
			return fmt.Errorf("unknown BEP3 key %X", key)
		}
		inv.keys = append(inv.keys, key)
	}
	if supplies != len(denoms) {
		return fmt.Errorf("missing supply: %d records for %d assets", supplies, len(denoms))
	}
	if history != inv.Completed {
		return fmt.Errorf("orphaned history index")
	}
	if !clock {
		return fmt.Errorf("missing previous block time")
	}
	return nil
}

func (inv *Inventory) readSupply(denoms map[string]bool, denom string, raw []byte) error {
	if !denoms[denom] {
		return fmt.Errorf("unexpected asset supply %q", denom)
	}
	var supply v1.AssetSupply
	if err := supply.Unmarshal(raw); err != nil {
		return fmt.Errorf("decode supply for %q: %w", denom, err)
	}
	if err := supply.Validate(denom); err != nil {
		return fmt.Errorf("supply for %q: %w", denom, err)
	}
	inv.Current = inv.Current.Add(supply.CurrentSupply)
	return nil
}

// AssetParams was the only v1 parameter. Check the exact subspace so no
// unrecognized state can be silently removed or left behind in x/params.
func readAssets(params sdk.KVStore, amino *codec.LegacyAmino) (v1.AssetParams, error) {
	it := sdk.KVStorePrefixIterator(params, []byte(types.ModuleName+"/"))
	var raw []byte
	if it.Valid() && string(it.Key()) == assetParamsKey {
		raw = bytes.Clone(it.Value())
		it.Next()
	}
	extra := it.Valid()
	if err := it.Close(); err != nil {
		return nil, fmt.Errorf("close BEP3 params iterator: %w", err)
	}
	if extra || raw == nil {
		return nil, fmt.Errorf("missing or unexpected BEP3 parameters")
	}
	var assets v1.AssetParams
	if err := amino.UnmarshalJSON(raw, &assets); err != nil {
		return nil, fmt.Errorf("invalid BEP3 parameters: %w", err)
	}
	return assets, nil
}

func checkSwap(height int64, store sdk.KVStore, denoms map[string]bool, id, value []byte) error {
	var swap v1.AtomicSwap
	if err := swap.Unmarshal(value); err != nil {
		return fmt.Errorf("decode swap: %w", err)
	}
	if err := swap.ValidateCompleted(); err != nil {
		return fmt.Errorf("invalid swap: %w", err)
	}
	if swap.ClosedBlock <= 0 || swap.ClosedBlock > height {
		return fmt.Errorf("invalid close height %d", swap.ClosedBlock)
	}
	if !bytes.Equal(swap.ID(), id) || !denoms[swap.Amount[0].Denom] {
		return fmt.Errorf("invalid swap ID or asset")
	}
	deletion := uint64(swap.ClosedBlock) + historyBlocks
	key := append([]byte{historyPrefix}, sdk.Uint64ToBigEndian(deletion)...)
	if !bytes.Equal(store.Get(append(key, id...)), id) {
		return fmt.Errorf("missing or incorrect history index")
	}
	return nil
}
