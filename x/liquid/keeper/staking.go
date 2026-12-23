package keeper

import (
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/kava-labs/kava/x/liquid/types"
)

// restoreShares moves existing shares from Liquid to the holder on the same
// validator. The validator and staking pools stay unchanged. Only the burn
// may call this, inside its cached context.
func (k Keeper) restoreShares(
	ctx sdk.Context, holder sdk.AccAddress, val sdk.ValAddress, shares sdk.Dec,
) (sdk.Coin, error) {
	backer := k.accountKeeper.GetModuleAddress(types.ModuleAccountName)
	if holder.Equals(backer) {
		return sdk.Coin{}, types.ErrUntransferableShares
	}
	// Incoming redelegations must remain with their owner for slashing.
	if k.stakingKeeper.HasReceivingRedelegation(ctx, backer, val) {
		return sdk.Coin{}, types.ErrRedelegationsNotCompleted
	}
	src, found := k.stakingKeeper.GetDelegation(ctx, backer, val)
	if !found {
		return sdk.Coin{}, types.ErrNoDelegatorForAddress
	}
	tokens, err := k.redemptionValue(ctx, val, backer, src.Shares, shares)
	if err != nil {
		return sdk.Coin{}, err
	}

	// Hooks are installed after keeper construction. Finish each delegation's
	// reward period before opening the next one, as in SDK Unbond and Delegate.
	hooks := k.stakingKeeper.Hooks()
	if err := hooks.BeforeDelegationSharesModified(ctx, backer, val); err != nil {
		return sdk.Coin{}, errorsmod.Wrap(err, "prepare Liquid delegation")
	}
	src.Shares = src.Shares.Sub(shares)
	if src.Shares.IsZero() {
		// RemoveDelegation invokes BeforeDelegationRemoved.
		if err := k.stakingKeeper.RemoveDelegation(ctx, src); err != nil {
			return sdk.Coin{}, errorsmod.Wrap(err, "remove Liquid delegation")
		}
	} else {
		k.stakingKeeper.SetDelegation(ctx, src)
		if err := hooks.AfterDelegationModified(ctx, backer, val); err != nil {
			return sdk.Coin{}, errorsmod.Wrap(err, "update Liquid delegation")
		}
	}

	dst, found := k.stakingKeeper.GetDelegation(ctx, holder, val)
	if found {
		if err := hooks.BeforeDelegationSharesModified(ctx, holder, val); err != nil {
			return sdk.Coin{}, errorsmod.Wrap(err, "prepare holder delegation")
		}
	} else {
		dst = stakingtypes.NewDelegation(holder, val, sdk.ZeroDec())
		if err := hooks.BeforeDelegationCreated(ctx, holder, val); err != nil {
			return sdk.Coin{}, errorsmod.Wrap(err, "create holder delegation")
		}
	}
	if err := k.trackDelegation(ctx, holder, tokens); err != nil {
		return sdk.Coin{}, err
	}
	dst.Shares = dst.Shares.Add(shares)
	k.stakingKeeper.SetDelegation(ctx, dst)
	if err := hooks.AfterDelegationModified(ctx, holder, val); err != nil {
		return sdk.Coin{}, errorsmod.Wrap(err, "update holder delegation")
	}
	return tokens, nil
}

// redemptionValue checks the backing and returns the whole token value
// before either delegation changes.
func (k Keeper) redemptionValue(
	ctx sdk.Context, val sdk.ValAddress, backer sdk.AccAddress, backing, shares sdk.Dec,
) (sdk.Coin, error) {
	if shares.GT(backing) {
		return sdk.Coin{}, errorsmod.Wrap(stakingtypes.ErrNotEnoughDelegationShares, backing.String())
	}
	validator, found := k.stakingKeeper.GetValidator(ctx, val)
	if !found {
		return sdk.Coin{}, types.ErrNoValidatorFound
	}
	if !validator.DelegatorShares.IsPositive() || backing.GT(validator.DelegatorShares) {
		return sdk.Coin{}, types.ErrUntransferableShares
	}
	// Use the same whole-token value as staking for the guard, vesting and
	// receipt. Converting this amount back to shares would lose fractions.
	value := validator.TokensFromShares(shares).TruncateInt()
	if !value.IsPositive() {
		return sdk.Coin{}, errorsmod.Wrap(types.ErrUntransferableShares, "bKAVA burn would return zero tokens")
	}
	remaining := backing.Sub(shares)
	if backer.Equals(val) && validator.TokensFromShares(remaining).TruncateInt().LT(validator.MinSelfDelegation) {
		return sdk.Coin{}, types.ErrSelfDelegationBelowMinimum
	}
	return sdk.NewCoin(k.stakingKeeper.BondDenom(ctx), value), nil
}

// trackDelegation mirrors x/bank's DelegateCoins bookkeeping. After the
// reward hooks, Bank used to see the holder's balance plus the incoming
// whole tokens immediately before delegating them. Only vesting accounts
// need this balance. No staking principal enters the holder's bank account.
func (k Keeper) trackDelegation(ctx sdk.Context, holder sdk.AccAddress, tokens sdk.Coin) error {
	account := k.accountKeeper.GetAccount(ctx, holder)
	if account == nil {
		return types.ErrUntransferableShares
	}
	if vesting, ok := account.(banktypes.VestingAccount); ok {
		balance := k.bankKeeper.GetBalance(ctx, holder, tokens.Denom)
		vesting.TrackDelegation(ctx.BlockTime(), sdk.NewCoins(balance.Add(tokens)), sdk.NewCoins(tokens))
		k.accountKeeper.SetAccount(ctx, account)
	}
	return nil
}
