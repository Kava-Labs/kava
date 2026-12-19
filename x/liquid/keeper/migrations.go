package keeper

import (
	"fmt"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/kava-labs/kava/x/liquid/types"
)

// Liquid creates its account on first use. Reading a chain that never minted
// a derivative must not allocate an account number.
func (k Keeper) moduleAccount(ctx sdk.Context) (*authtypes.ModuleAccount, error) {
	addr := k.accountKeeper.GetModuleAddress(types.ModuleAccountName)
	account := k.accountKeeper.GetAccount(ctx, addr)
	if account == nil {
		return nil, nil
	}
	acc, ok := account.(*authtypes.ModuleAccount)
	if !ok || acc.GetName() != types.ModuleAccountName {
		return nil, fmt.Errorf("invalid liquid module account at %s", addr)
	}
	if err := acc.Validate(); err != nil {
		return nil, fmt.Errorf("invalid liquid module account: %w", err)
	}
	return acc, nil
}

// ValidateModuleAccount rejects a restored account with stale or missing permissions.
func (k Keeper) ValidateModuleAccount(ctx sdk.Context) error {
	acc, err := k.moduleAccount(ctx)
	if err != nil || acc == nil {
		return err
	}
	return validatePermissions(acc.Permissions)
}

func validatePermissions(permissions []string) error {
	if !slices.Equal(permissions, []string{authtypes.Burner}) {
		return fmt.Errorf("liquid module account must have only the burner permission, got %v", permissions)
	}
	return nil
}

// Migrate1to2 revokes minting on the existing account without replacing its base account.
func (k Keeper) Migrate1to2(ctx sdk.Context) error {
	acc, err := k.moduleAccount(ctx)
	if err != nil || acc == nil {
		return err
	}
	before := len(acc.Permissions)
	acc.Permissions = slices.DeleteFunc(acc.Permissions, func(p string) bool { return p == authtypes.Minter })
	if err := validatePermissions(acc.Permissions); err != nil {
		return err
	}
	if len(acc.Permissions) != before {
		k.accountKeeper.SetModuleAccount(ctx, acc)
	}
	return nil
}
