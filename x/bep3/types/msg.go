package types

import (
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// Preserve historical messages for transaction queries but reject new swaps before fees.
var errRetired = sdkerrors.ErrNotSupported.Wrap("BEP3 atomic swaps are closed")

func (MsgCreateAtomicSwap) ValidateBasic() error { return errRetired }
func (MsgClaimAtomicSwap) ValidateBasic() error  { return errRetired }
func (MsgRefundAtomicSwap) ValidateBasic() error { return errRetired }

func swapSigners(from string) []sdk.AccAddress {
	addr, err := sdk.AccAddressFromBech32(from)
	if err != nil {
		return nil
	}
	return []sdk.AccAddress{addr}
}

func (m MsgCreateAtomicSwap) GetSigners() []sdk.AccAddress { return swapSigners(m.From) }
func (m MsgClaimAtomicSwap) GetSigners() []sdk.AccAddress  { return swapSigners(m.From) }
func (m MsgRefundAtomicSwap) GetSigners() []sdk.AccAddress { return swapSigners(m.From) }
