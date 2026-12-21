package types

import errorsmod "cosmossdk.io/errors"

// DONTCOVER

var (
	// ErrEmptyInput error for empty input
	ErrEmptyInput = errorsmod.Register(ModuleName, 2, "input must not be empty")
	// ErrNoDepositFound error when no deposit is found for an address
	ErrNoDepositFound = errorsmod.Register(ModuleName, 3, "no deposit found")
	// ErrInvalidWithdrawDenom error for invalid withdraw denoms
	ErrInvalidWithdrawDenom = errorsmod.Register(ModuleName, 5, "invalid withdraw denom")
)
