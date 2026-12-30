package types

import (
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
)

// AccountKeeper checks the module account during genesis and migration.
type AccountKeeper interface {
	GetAccount(sdk.Context, sdk.AccAddress) auth.AccountI
	GetModuleAccount(sdk.Context, string) auth.ModuleAccountI
	ValidatePermissions(auth.ModuleAccountI) error
}

// BankKeeper provides read-only custody checks. Only settlement sends coins.
type BankKeeper interface {
	GetAllBalances(sdk.Context, sdk.AccAddress) sdk.Coins
}
