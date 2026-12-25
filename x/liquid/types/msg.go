package types

import (
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/auth/migrations/legacytx"
)

const (
	// TypeMsgMintDerivative represents the type string for MsgMintDerivative
	TypeMsgMintDerivative = "mint_derivative"
	// TypeMsgBurnDerivative represents the type string for MsgBurnDerivative
	TypeMsgBurnDerivative = "burn_derivative"
	// TypeMsgBurnUndelegate defines the type for MsgBurnUndelegate.
	TypeMsgBurnUndelegate = "burn_undelegate"
)

// ensure Msg interface compliance at compile time
var (
	_ sdk.Msg            = &MsgMintDerivative{}
	_ legacytx.LegacyMsg = &MsgMintDerivative{}
	_ sdk.Msg            = &MsgBurnDerivative{}
	_ legacytx.LegacyMsg = &MsgBurnDerivative{}
	_ sdk.Msg            = &MsgBurnUndelegate{}
	_ legacytx.LegacyMsg = &MsgBurnUndelegate{}
)

// NewMsgMintDerivative returns a new MsgMintDerivative
func NewMsgMintDerivative(sender sdk.AccAddress, validator sdk.ValAddress, amount sdk.Coin) MsgMintDerivative {
	return MsgMintDerivative{
		Sender:    sender.String(),
		Validator: validator.String(),
		Amount:    amount,
	}
}

// Route return the message type used for routing the message.
func (msg MsgMintDerivative) Route() string { return RouterKey }

// Type returns a human-readable string for the message, intended for utilization within tags.
func (msg MsgMintDerivative) Type() string { return TypeMsgMintDerivative }

// ValidateBasic rejects new mints before ante processing while keeping historical messages decodable.
func (MsgMintDerivative) ValidateBasic() error {
	return sdkerrors.ErrNotSupported.Wrap("bKAVA minting is closed")
}

// GetSignBytes gets the canonical byte representation of the Msg.
func (msg MsgMintDerivative) GetSignBytes() []byte {
	bz := ModuleCdc.MustMarshalJSON(&msg)
	return sdk.MustSortJSON(bz)
}

// GetSigners returns the addresses of signers that must sign.
func (msg MsgMintDerivative) GetSigners() []sdk.AccAddress {
	sender, err := sdk.AccAddressFromBech32(msg.Sender)
	if err != nil {
		panic(err)
	}
	return []sdk.AccAddress{sender}
}

// NewMsgBurnDerivative returns a new MsgBurnDerivative
func NewMsgBurnDerivative(sender sdk.AccAddress, validator sdk.ValAddress, amount sdk.Coin) MsgBurnDerivative {
	return MsgBurnDerivative{
		Sender:    sender.String(),
		Validator: validator.String(),
		Amount:    amount,
	}
}

// Route return the message type used for routing the message.
func (msg MsgBurnDerivative) Route() string { return RouterKey }

// Type returns a human-readable string for the message, intended for utilization within tags.
func (msg MsgBurnDerivative) Type() string { return TypeMsgBurnDerivative }

// ValidateBasic does a simple validation check that doesn't require access to any other information.
func (msg MsgBurnDerivative) ValidateBasic() error {
	_, err := validateBurn(msg.Sender, msg.Validator, msg.Amount)
	return err
}

func validateBurn(sender, validator string, amount sdk.Coin) (sdk.ValAddress, error) {
	if _, err := sdk.AccAddressFromBech32(sender); err != nil {
		return nil, errorsmod.Wrap(sdkerrors.ErrInvalidAddress, err.Error())
	}
	val, err := sdk.ValAddressFromBech32(validator)
	if err != nil {
		return nil, errorsmod.Wrap(sdkerrors.ErrInvalidAddress, err.Error())
	}
	if amount.IsNil() || !amount.IsValid() || amount.IsZero() {
		return nil, errorsmod.Wrapf(sdkerrors.ErrInvalidCoins, "'%s'", amount)
	}
	return val, nil
}

// GetSignBytes gets the canonical byte representation of the Msg.
func (msg MsgBurnDerivative) GetSignBytes() []byte {
	bz := ModuleCdc.MustMarshalJSON(&msg)
	return sdk.MustSortJSON(bz)
}

// GetSigners returns the addresses of signers that must sign.
func (msg MsgBurnDerivative) GetSigners() []sdk.AccAddress {
	sender, err := sdk.AccAddressFromBech32(msg.Sender)
	if err != nil {
		panic(err)
	}
	return []sdk.AccAddress{sender}
}

// NewMsgBurnUndelegate returns a new MsgBurnUndelegate.
func NewMsgBurnUndelegate(sender sdk.AccAddress, validator sdk.ValAddress, amount sdk.Coin) MsgBurnUndelegate {
	return MsgBurnUndelegate{Sender: sender.String(), Validator: validator.String(), Amount: amount}
}

func (msg MsgBurnUndelegate) Route() string { return RouterKey }
func (msg MsgBurnUndelegate) Type() string  { return TypeMsgBurnUndelegate }

func (msg MsgBurnUndelegate) ValidateBasic() error {
	val, err := validateBurn(msg.Sender, msg.Validator, msg.Amount)
	if err != nil {
		return err
	}
	if msg.Amount.Denom != GetLiquidStakingTokenDenom(DefaultDerivativeDenom, val) {
		return errorsmod.Wrap(ErrInvalidDenom, "derivative denom does not match validator")
	}
	return nil
}

func (msg MsgBurnUndelegate) GetSignBytes() []byte {
	return sdk.MustSortJSON(ModuleCdc.MustMarshalJSON(&msg))
}

func (msg MsgBurnUndelegate) GetSigners() []sdk.AccAddress {
	return []sdk.AccAddress{sdk.MustAccAddressFromBech32(msg.Sender)}
}
