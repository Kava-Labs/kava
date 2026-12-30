package types

import (
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// Historical transactions still decode. Reject new Swap operations before fees.
var errRetired = sdkerrors.ErrNotSupported.Wrap("Kava Swap is closed")

func (MsgDeposit) ValidateBasic() error            { return errRetired }
func (MsgWithdraw) ValidateBasic() error           { return errRetired }
func (MsgSwapExactForTokens) ValidateBasic() error { return errRetired }
func (MsgSwapForExactTokens) ValidateBasic() error { return errRetired }

func signers(address string) []sdk.AccAddress {
	addr, err := sdk.AccAddressFromBech32(address)
	if err != nil {
		return nil
	}
	return []sdk.AccAddress{addr}
}

func (m MsgDeposit) GetSigners() []sdk.AccAddress            { return signers(m.Depositor) }
func (m MsgWithdraw) GetSigners() []sdk.AccAddress           { return signers(m.From) }
func (m MsgSwapExactForTokens) GetSigners() []sdk.AccAddress { return signers(m.Requester) }
func (m MsgSwapForExactTokens) GetSigners() []sdk.AccAddress { return signers(m.Requester) }
