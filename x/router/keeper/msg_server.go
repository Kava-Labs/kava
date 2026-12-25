package keeper

import (
	"context"
	"errors"
	"time"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	earntypes "github.com/kava-labs/kava/x/earn/types"
	liquidtypes "github.com/kava-labs/kava/x/liquid/types"
	"github.com/kava-labs/kava/x/router/types"
)

type msgServer struct {
	types.UnimplementedMsgServer
	keeper Keeper
}

// NewMsgServerImpl returns an implementation of the module's MsgServer interface
// for the provided Keeper.
func NewMsgServerImpl(keeper Keeper) types.MsgServer {
	return &msgServer{keeper: keeper}
}

var _ types.MsgServer = (*msgServer)(nil)

// WithdrawBurn removes staking derivatives from an earn vault and converts them back to a staking delegation.
func (m msgServer) WithdrawBurn(goCtx context.Context, msg *types.MsgWithdrawBurn) (*types.MsgWithdrawBurnResponse, error) {
	if err := m.withdrawBurn(sdk.UnwrapSDKContext(goCtx), msg.From, msg.Validator, msg.Amount, false); err != nil {
		return nil, err
	}
	return &types.MsgWithdrawBurnResponse{}, nil
}

// WithdrawBurnUndelegate removes staking derivatives from an earn vault, converts them to a staking delegation,
// then undelegates them from their validator.
func (m msgServer) WithdrawBurnUndelegate(goCtx context.Context, msg *types.MsgWithdrawBurnUndelegate) (*types.MsgWithdrawBurnUndelegateResponse, error) {
	if err := m.withdrawBurn(sdk.UnwrapSDKContext(goCtx), msg.From, msg.Validator, msg.Amount, true); err != nil {
		return nil, err
	}
	return &types.MsgWithdrawBurnUndelegateResponse{}, nil
}

func (m msgServer) withdrawBurn(ctx sdk.Context, from, validator string, amount sdk.Coin, undelegate bool) error {
	depositor, err := sdk.AccAddressFromBech32(from)
	if err != nil {
		return errorsmod.Wrap(err, "invalid depositor")
	}
	val, err := sdk.ValAddressFromBech32(validator)
	if err != nil {
		return errorsmod.Wrap(err, "invalid validator")
	}
	tokenAmount, err := m.keeper.liquidKeeper.DerivativeFromTokens(ctx, val, amount)
	if err != nil {
		return errorsmod.Wrap(err, "convert staking tokens to bKAVA")
	}

	// A failed burn or unbond must also undo the Earn withdrawal.
	ctx, commit := ctx.CacheContext()
	withdrawnAmount, err := m.keeper.earnKeeper.Withdraw(ctx, depositor, tokenAmount, earntypes.STRATEGY_TYPE_SAVINGS)
	if err != nil {
		return errorsmod.Wrap(err, "withdraw bKAVA from Earn")
	}
	if undelegate {
		increase, completionTime, err := m.keeper.liquidKeeper.BurnUndelegate(ctx, depositor, val, withdrawnAmount)
		// Retain the Router error code and the original ukava request in the event.
		if errors.Is(err, liquidtypes.ErrZeroUnbondingAmount) {
			return types.ErrZeroUnbondingAmount
		}
		if err != nil {
			return err //nolint:wrapcheck // Liquid already adds the original Router error context.
		}
		ctx.EventManager().EmitEvent(sdk.NewEvent(
			stakingtypes.EventTypeUnbond,
			sdk.NewAttribute(stakingtypes.AttributeKeyValidator, val.String()),
			sdk.NewAttribute(sdk.AttributeKeyAmount, amount.String()),
			sdk.NewAttribute(stakingtypes.AttributeKeyCompletionTime, completionTime.Format(time.RFC3339)),
			sdk.NewAttribute(types.AttributeKeyUnbondingAmount, sdk.NewCoin(amount.Denom, increase).String()),
		))
	} else if _, err := m.keeper.liquidKeeper.BurnDerivative(ctx, depositor, val, withdrawnAmount); err != nil {
		return errorsmod.Wrap(err, "burn bKAVA")
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		sdk.EventTypeMessage,
		sdk.NewAttribute(sdk.AttributeKeyModule, types.ModuleName),
		sdk.NewAttribute(sdk.AttributeKeySender, depositor.String()),
	))
	commit()
	return nil
}
