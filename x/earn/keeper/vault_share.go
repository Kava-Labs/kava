package keeper

import (
	"fmt"
	"math/big"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/x/earn/types"
)

// ConvertToShares converts a given amount of tokens to shares.
func (k *Keeper) ConvertToShares(ctx sdk.Context, assets sdk.Coin) (types.VaultShare, error) {
	totalShares, found := k.GetVaultTotalShares(ctx, assets.Denom)
	if !found {
		// No shares issued yet, so shares are issued 1:1
		return types.NewVaultShare(assets.Denom, sdk.NewDecFromInt(assets.Amount)), nil
	}

	totalValue, err := k.GetVaultTotalValue(ctx, assets.Denom)
	if err != nil {
		return types.VaultShare{}, err
	}

	if totalValue.Amount.IsZero() {
		return types.VaultShare{}, fmt.Errorf("total value of vault is zero")
	}

	// sharePrice   = totalValue / totalShares
	// issuedShares = assets / sharePrice
	// issuedShares = assets / (totalValue / totalShares)
	//              = assets * (totalShares / totalValue)
	//              = (assets * totalShares) / totalValue
	//
	// Multiply by reciprocal of sharePrice to avoid two divisions and limit
	// rounding to one time. Per-share price is also not used as there is a loss
	// of precision.

	// Division is done at the last step as there is a slight amount that is
	// rounded down.
	// For example:
	// 100 * 100 / 105   == 10000 / 105                == 95.238095238095238095
	// 100 * (100 / 105) == 100 * 0.952380952380952380 == 95.238095238095238000
	//                    rounded down and truncated ^    loss of precision ^
	issuedShares := sdk.NewDecFromInt(assets.Amount).Mul(totalShares.Amount).QuoTruncate(sdk.NewDecFromInt(totalValue.Amount))

	if issuedShares.IsZero() {
		return types.VaultShare{}, fmt.Errorf("share count is zero")
	}

	return types.NewVaultShare(assets.Denom, issuedShares), nil
}

// ConvertToAssets converts a given amount of shares to tokens.
func (k *Keeper) ConvertToAssets(ctx sdk.Context, share types.VaultShare) (sdk.Coin, error) {
	totalVaultShares, found := k.GetVaultTotalShares(ctx, share.Denom)
	if !found {
		return sdk.Coin{}, fmt.Errorf("vault for %s not found", share.Denom)
	}

	totalValue, err := k.GetVaultTotalValue(ctx, share.Denom)
	if err != nil {
		return sdk.Coin{}, err
	}

	supply := totalVaultShares.Amount
	if !supply.IsPositive() || share.Amount.IsNegative() || share.Amount.GT(supply) {
		return sdk.Coin{}, types.ErrInsufficientValue
	}
	// Both share counts use the same scale. The intermediate product may
	// exceed the SDK decimal range even though the quotient fits in a coin.
	value := new(big.Int).Mul(totalValue.Amount.BigInt(), share.Amount.BigInt())
	value.Quo(value, supply.BigInt())
	return sdk.NewCoin(share.Denom, sdkmath.NewIntFromBigInt(value)), nil
}

// withdrawalShares rounds the cost of an exact asset withdrawal up to the
// next representable share. This keeps the price of every remaining share
// from decreasing. The amount paid is never rounded.
func withdrawalShares(amount, assets sdkmath.Int, supply, owned sdk.Dec) (sdk.Dec, error) {
	if !amount.IsPositive() || amount.GT(assets) || !supply.IsPositive() || owned.GT(supply) {
		return sdk.Dec{}, types.ErrInsufficientValue
	}

	// Work in units of 10^-18 shares. Comparing the rounded debit to owned
	// is equivalent to checking amount <= floor(assets * owned / supply).
	total := supply.BigInt()
	debit := new(big.Int).Mul(amount.BigInt(), total)
	var remainder big.Int
	debit.QuoRem(debit, assets.BigInt(), &remainder)
	if remainder.Sign() != 0 {
		// Rounding up costs (assets - remainder) / total extra asset units.
		// Reject a cost of one or more, which could even leave assets
		// behind after the last share is removed.
		if new(big.Int).Sub(assets.BigInt(), &remainder).Cmp(total) >= 0 {
			return sdk.Dec{}, types.ErrInsufficientAmount
		}
		debit.Add(debit, big.NewInt(1))
	}
	if debit.Cmp(owned.BigInt()) > 0 {
		return sdk.Dec{}, types.ErrInsufficientValue
	}
	return sdk.NewDecFromBigIntWithPrec(debit, sdk.Precision), nil
}
