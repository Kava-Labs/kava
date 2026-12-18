package types

import (
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// Selections is the repeated field type used by historical claim messages.
type Selections []Selection

// ClaimMsgTypeURLs identifies the retired claims to remove from EIP-712 parameters.
func ClaimMsgTypeURLs() []string {
	return []string{
		sdk.MsgTypeURL(&MsgClaimUSDXMintingReward{}),
		sdk.MsgTypeURL(&MsgClaimHardReward{}),
		sdk.MsgTypeURL(&MsgClaimDelegatorReward{}),
		sdk.MsgTypeURL(&MsgClaimSwapReward{}),
		sdk.MsgTypeURL(&MsgClaimSavingsReward{}),
		sdk.MsgTypeURL(&MsgClaimEarnReward{}),
	}
}

// Historical transactions still unpack into sdk.Msg. Reject new claims during
// basic validation, including in CheckTx before the message router is used.
var errRetired = sdkerrors.ErrNotSupported.Wrap("incentive claims are closed")

func (MsgClaimUSDXMintingReward) ValidateBasic() error { return errRetired }
func (MsgClaimHardReward) ValidateBasic() error        { return errRetired }
func (MsgClaimDelegatorReward) ValidateBasic() error   { return errRetired }
func (MsgClaimSwapReward) ValidateBasic() error        { return errRetired }
func (MsgClaimSavingsReward) ValidateBasic() error     { return errRetired }
func (MsgClaimEarnReward) ValidateBasic() error        { return errRetired }

func claimSigners(sender string) []sdk.AccAddress {
	addr, err := sdk.AccAddressFromBech32(sender)
	if err != nil {
		return nil
	}
	return []sdk.AccAddress{addr}
}

func (m MsgClaimUSDXMintingReward) GetSigners() []sdk.AccAddress { return claimSigners(m.Sender) }
func (m MsgClaimHardReward) GetSigners() []sdk.AccAddress        { return claimSigners(m.Sender) }
func (m MsgClaimDelegatorReward) GetSigners() []sdk.AccAddress   { return claimSigners(m.Sender) }
func (m MsgClaimSwapReward) GetSigners() []sdk.AccAddress        { return claimSigners(m.Sender) }
func (m MsgClaimSavingsReward) GetSigners() []sdk.AccAddress     { return claimSigners(m.Sender) }
func (m MsgClaimEarnReward) GetSigners() []sdk.AccAddress        { return claimSigners(m.Sender) }
