package v2

import (
	"bytes"
	"fmt"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/kava-labs/kava/x/kavadist/types"
)

// Migrate removes the inflation clock and schedules. The account and balances
// remain in x/auth and x/bank because other modules still use them.
func Migrate(ctx sdk.Context, store, params sdk.KVStore, ak types.AccountKeeper) error {
	if err := RevokeMinter(ctx, ak); err != nil {
		return err
	}
	if err := clearPrefix(store, nil); err != nil {
		return err
	}
	// x/params stores keys as "<subspace>/<key>".
	return clearPrefix(params, []byte(types.ModuleName+"/"))
}

// RevokeMinter also applies to accounts imported from a legacy genesis.
func RevokeMinter(ctx sdk.Context, ak types.AccountKeeper) error {
	// GetModuleAccount would create a missing account during the upgrade.
	acc, ok := ak.GetAccount(ctx, authtypes.NewModuleAddress(types.KavaDistMacc)).(*authtypes.ModuleAccount)
	if !ok || acc.GetName() != types.KavaDistMacc {
		return fmt.Errorf("missing or invalid %s module account", types.KavaDistMacc)
	}
	if err := acc.Validate(); err != nil {
		return fmt.Errorf("invalid %s module account: %w", types.KavaDistMacc, err)
	}
	if acc.HasPermission(authtypes.Minter) {
		acc.Permissions = slices.DeleteFunc(acc.Permissions, func(p string) bool { return p == authtypes.Minter })
		ak.SetModuleAccount(ctx, acc)
	}
	return nil
}

// The v1 stores have a single timestamp and three parameter keys. Collect
// keys before deleting them so no writes occur while the iterator is open.
func clearPrefix(store sdk.KVStore, prefix []byte) error {
	it := sdk.KVStorePrefixIterator(store, prefix)
	var keys [][]byte
	for ; it.Valid(); it.Next() {
		keys = append(keys, bytes.Clone(it.Key()))
	}
	if err := it.Close(); err != nil {
		return fmt.Errorf("close kavadist state iterator: %w", err)
	}
	for _, key := range keys {
		store.Delete(key)
	}
	return nil
}
