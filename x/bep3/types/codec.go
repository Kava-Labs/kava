package types

import (
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/tx"
	authzcodec "github.com/cosmos/cosmos-sdk/x/authz/codec"
)

// RegisterLegacyAminoCodec preserves the names used in historical transactions.
func RegisterLegacyAminoCodec(cdc *codec.LegacyAmino) {
	cdc.RegisterConcrete(&MsgCreateAtomicSwap{}, "bep3/MsgCreateAtomicSwap", nil)
	cdc.RegisterConcrete(&MsgRefundAtomicSwap{}, "bep3/MsgRefundAtomicSwap", nil)
	cdc.RegisterConcrete(&MsgClaimAtomicSwap{}, "bep3/MsgClaimAtomicSwap", nil)
}

// RegisterInterfaces permits decoding historical transactions and their results.
func RegisterInterfaces(registry codectypes.InterfaceRegistry) {
	registry.RegisterImplementations((*sdk.Msg)(nil),
		&MsgCreateAtomicSwap{}, &MsgRefundAtomicSwap{}, &MsgClaimAtomicSwap{},
	)
	registry.RegisterImplementations((*tx.MsgResponse)(nil),
		&MsgCreateAtomicSwapResponse{}, &MsgRefundAtomicSwapResponse{}, &MsgClaimAtomicSwapResponse{},
	)
}

func init() {
	RegisterLegacyAminoCodec(authzcodec.Amino)
}
