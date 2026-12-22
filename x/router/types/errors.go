package types

import errorsmod "cosmossdk.io/errors"

const codeZeroUnbondingAmount = 2

var ErrZeroUnbondingAmount = errorsmod.Register(
	ModuleName, codeZeroUnbondingAmount, "bKAVA withdrawal would unbond zero tokens",
)
