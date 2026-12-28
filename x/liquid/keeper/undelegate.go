package keeper

import (
	"time"

	errorsmod "cosmossdk.io/errors"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/x/liquid/types"
)

// BurnUndelegate burns the holder's derivatives and unbonds only the shares
// restored by that burn. A failed undelegation must also undo the burn.
func (k Keeper) BurnUndelegate(
	ctx sdk.Context, holder sdk.AccAddress, validator sdk.ValAddress, amount sdk.Coin,
) (sdkmath.Int, time.Time, error) {
	ctx, commit := ctx.CacheContext()
	shares, err := k.BurnDerivative(ctx, holder, validator, amount)
	if err != nil {
		return sdkmath.Int{}, time.Time{}, errorsmod.Wrap(err, "burn bKAVA")
	}

	// The SDK can round a positive number of shares down to zero tokens.
	// Entries created in the same block can merge, so measure the balance
	// increase even when there was already a pending unbonding.
	before := k.unbondingBalance(ctx, holder, validator)
	completion, err := k.stakingKeeper.Undelegate(ctx, holder, validator, shares)
	if err != nil {
		return sdkmath.Int{}, time.Time{}, errorsmod.Wrap(err, "undelegate restored shares")
	}
	increase := k.unbondingBalance(ctx, holder, validator).Sub(before)
	if !increase.IsPositive() {
		return sdkmath.Int{}, time.Time{}, types.ErrZeroUnbondingAmount
	}
	commit()
	return increase, completion, nil
}

func (k Keeper) unbondingBalance(ctx sdk.Context, holder sdk.AccAddress, validator sdk.ValAddress) sdkmath.Int {
	ubd, _ := k.stakingKeeper.GetUnbondingDelegation(ctx, holder, validator)
	total := sdkmath.ZeroInt()
	for _, entry := range ubd.Entries {
		total = total.Add(entry.Balance)
	}
	return total
}
