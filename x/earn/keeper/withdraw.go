package keeper

import (
	"fmt"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/x/earn/types"
)

// Withdraw pays the requested vault assets and debits the minimum shares
// that cover them at the pre-withdrawal price.
func (k *Keeper) Withdraw(
	ctx sdk.Context,
	from sdk.AccAddress,
	wantAmount sdk.Coin,
	withdrawStrategy types.StrategyType,
) (sdk.Coin, error) {
	// Get AllowedVault, if not found (not a valid vault), return error
	allowedVault, found := k.GetAllowedVault(ctx, wantAmount.Denom)
	if !found {
		return sdk.Coin{}, types.ErrInvalidVaultDenom
	}

	if wantAmount.IsNil() || !wantAmount.IsPositive() {
		return sdk.Coin{}, types.ErrInsufficientAmount
	}

	// Check if withdraw strategy is supported by vault
	if !allowedVault.IsStrategyAllowed(withdrawStrategy) {
		return sdk.Coin{}, types.ErrInvalidVaultStrategy
	}

	// Check if VaultRecord exists
	vaultRecord, found := k.GetVaultRecord(ctx, wantAmount.Denom)
	if !found {
		return sdk.Coin{}, types.ErrVaultRecordNotFound
	}

	// Get account share record for the vault
	vaultShareRecord, found := k.GetVaultShareRecord(ctx, from)
	if !found {
		return sdk.Coin{}, types.ErrVaultShareRecordNotFound
	}

	strategy, err := k.GetStrategy(withdrawStrategy)
	if err != nil {
		return sdk.Coin{}, err
	}
	ctx, commit := ctx.CacheContext()
	assets, err := strategy.GetEstimatedTotalAssets(ctx, wantAmount.Denom)
	if err != nil {
		return sdk.Coin{}, fmt.Errorf("failed to get strategy assets: %w", err)
	}

	owned := vaultShareRecord.Shares.AmountOf(wantAmount.Denom)
	debit, err := withdrawalShares(wantAmount.Amount, assets.Amount, vaultRecord.TotalShares.Amount, owned)
	if err != nil {
		return sdk.Coin{}, err
	}
	withdrawShares := types.NewVaultShare(wantAmount.Denom, debit)

	// Both strategies can cap their payment at the available deposit. Only
	// forward funds received by this withdrawal, even if Earn holds other
	// coins of the same denomination. Discard partial transfers on failure.
	addr := k.accountKeeper.GetModuleAccount(ctx, types.ModuleName).GetAddress()
	before := k.bankKeeper.GetBalance(ctx, addr, wantAmount.Denom)
	if err := strategy.Withdraw(ctx, wantAmount); err != nil {
		return sdk.Coin{}, fmt.Errorf("failed to withdraw from strategy: %w", err)
	}
	after := k.bankKeeper.GetBalance(ctx, addr, wantAmount.Denom)
	if !after.Amount.Sub(before.Amount).Equal(wantAmount.Amount) {
		return sdk.Coin{}, errorsmod.Wrap(types.ErrInsufficientValue, "strategy payment differs from requested amount")
	}
	err = k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.ModuleName, from, sdk.NewCoins(wantAmount))
	if err != nil {
		return sdk.Coin{}, fmt.Errorf("failed to pay vault owner: %w", err)
	}

	// Preserve all positive shares, even when their value currently rounds
	// down to zero. Removing them would transfer value to the other owners.
	vaultShareRecord.Shares = vaultShareRecord.Shares.Sub(withdrawShares)
	vaultRecord.TotalShares = vaultRecord.TotalShares.Sub(withdrawShares)

	// Update VaultRecord and VaultShareRecord, deletes if zero supply
	k.UpdateVaultRecord(ctx, vaultRecord)
	k.UpdateVaultShareRecord(ctx, vaultShareRecord)

	ctx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeVaultWithdraw,
			sdk.NewAttribute(types.AttributeKeyVaultDenom, wantAmount.Denom),
			sdk.NewAttribute(types.AttributeKeyOwner, from.String()),
			sdk.NewAttribute(types.AttributeKeyShares, withdrawShares.Amount.String()),
			sdk.NewAttribute(sdk.AttributeKeyAmount, wantAmount.Amount.String()),
		),
	)

	commit()
	return wantAmount, nil
}

// WithdrawFromModuleAccount removes the amount of supplied tokens from a vault and transfers it
// back to the module account. The module account must be unblocked from receiving transfers.
func (k *Keeper) WithdrawFromModuleAccount(
	ctx sdk.Context,
	from string,
	wantAmount sdk.Coin,
	withdrawStrategy types.StrategyType,
) (sdk.Coin, error) {
	// Ensure the module account exists to prevent SendCoins from creating a new non-module account.
	acc := k.accountKeeper.GetModuleAccount(ctx, from)
	if acc == nil {
		return sdk.Coin{}, fmt.Errorf("module account not found: %s", from)
	}
	return k.Withdraw(ctx, acc.GetAddress(), wantAmount, withdrawStrategy)
}
