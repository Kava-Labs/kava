package types

import (
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/tx"
	authzcodec "github.com/cosmos/cosmos-sdk/x/authz/codec"
)

// RegisterLegacyAminoCodec preserves the names in historical Amino transactions.
func RegisterLegacyAminoCodec(cdc *codec.LegacyAmino) {
	cdc.RegisterConcrete(&MsgClaimUSDXMintingReward{}, "incentive/MsgClaimUSDXMintingReward", nil)
	cdc.RegisterConcrete(&MsgClaimHardReward{}, "incentive/MsgClaimHardReward", nil)
	cdc.RegisterConcrete(&MsgClaimDelegatorReward{}, "incentive/MsgClaimDelegatorReward", nil)
	cdc.RegisterConcrete(&MsgClaimSwapReward{}, "incentive/MsgClaimSwapReward", nil)
	cdc.RegisterConcrete(&MsgClaimSavingsReward{}, "incentive/MsgClaimSavingsReward", nil)
	cdc.RegisterConcrete(&MsgClaimEarnReward{}, "incentive/MsgClaimEarnReward", nil)
}

// RegisterInterfaces permits decoding old transactions and their results.
// No message service handles these requests.
func RegisterInterfaces(registry codectypes.InterfaceRegistry) {
	registry.RegisterImplementations((*sdk.Msg)(nil),
		&MsgClaimUSDXMintingReward{},
		&MsgClaimHardReward{},
		&MsgClaimDelegatorReward{},
		&MsgClaimSwapReward{},
		&MsgClaimSavingsReward{},
		&MsgClaimEarnReward{},
	)
	registry.RegisterImplementations((*tx.MsgResponse)(nil),
		&MsgClaimUSDXMintingRewardResponse{},
		&MsgClaimHardRewardResponse{},
		&MsgClaimDelegatorRewardResponse{},
		&MsgClaimSwapRewardResponse{},
		&MsgClaimSavingsRewardResponse{},
		&MsgClaimEarnRewardResponse{},
	)
}

func init() {
	RegisterLegacyAminoCodec(authzcodec.Amino)
}
