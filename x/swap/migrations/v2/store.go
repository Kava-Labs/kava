// Package v2 retires Swap after the upgrade coordinator returns all reserves.
package v2

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/kava-labs/kava/x/swap/types"
)

const (
	Version      = 2
	paramPrefix  = types.ModuleName + "/"
	allowedPools = paramPrefix + "AllowedPools"
	swapFee      = paramPrefix + "SwapFee"
)

// CheckVersion prevents the SDK from initializing a missing version or
// skipping outstanding positions when the version map says Swap is retired.
func CheckVersion(
	ctx sdk.Context, from uint64, store, params sdk.KVStore,
	accounts types.AccountKeeper, bank types.BankKeeper,
) error {
	switch from {
	case 1:
		// Settlement checks the records and custody before any payment.
		return nil
	case Version:
		return checkSettled(ctx, store, params, accounts, bank, false)
	default:
		return fmt.Errorf("unexpected Swap consensus version %d", from)
	}
}

// Migrate can only remove the two obsolete parameters. Running SDK migrations
// without first settling outstanding liquidity must fail without discarding it.
func Migrate(ctx sdk.Context, store, params sdk.KVStore, accounts types.AccountKeeper, bank types.BankKeeper) error {
	if err := checkSettled(ctx, store, params, accounts, bank, true); err != nil {
		return err
	}
	params.Delete([]byte(allowedPools))
	params.Delete([]byte(swapFee))
	return nil
}

func checkSettled(
	ctx sdk.Context, store, params sdk.KVStore,
	accounts types.AccountKeeper, bank types.BankKeeper, allowParams bool,
) error {
	// GetModuleAccount would silently create a missing account.
	addr := auth.NewModuleAddress(types.ModuleName)
	acc, ok := accounts.GetAccount(ctx, addr).(*auth.ModuleAccount)
	if !ok || acc == nil || acc.GetName() != types.ModuleName || acc.Validate() != nil || len(acc.Permissions) != 0 {
		return fmt.Errorf("missing or invalid Swap module account")
	}
	if balance := bank.GetAllBalances(ctx, addr); !balance.Empty() {
		return fmt.Errorf("unsettled Swap balance %s", balance)
	}
	it := store.Iterator(nil, nil)
	hasState := it.Valid()
	if err := it.Close(); err != nil {
		return fmt.Errorf("close Swap iterator: %w", err)
	}
	if hasState {
		return fmt.Errorf("unsettled Swap records")
	}
	it = sdk.KVStorePrefixIterator(params, []byte(paramPrefix))
	defer it.Close()
	for ; it.Valid(); it.Next() {
		key := string(it.Key())
		if !allowParams || (key != allowedPools && key != swapFee) {
			return fmt.Errorf("unexpected Swap parameter %q", key)
		}
	}
	return nil
}
