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
	cdc.RegisterConcrete(&MsgDeposit{}, "swap/MsgDeposit", nil)
	cdc.RegisterConcrete(&MsgWithdraw{}, "swap/MsgWithdraw", nil)
	cdc.RegisterConcrete(&MsgSwapExactForTokens{}, "swap/MsgSwapExactForTokens", nil)
	cdc.RegisterConcrete(&MsgSwapForExactTokens{}, "swap/MsgSwapForExactTokens", nil)
}

// RegisterInterfaces permits decoding historical transactions and their results.
func RegisterInterfaces(registry codectypes.InterfaceRegistry) {
	registry.RegisterImplementations((*sdk.Msg)(nil),
		&MsgDeposit{}, &MsgWithdraw{}, &MsgSwapExactForTokens{}, &MsgSwapForExactTokens{},
	)
	registry.RegisterImplementations((*tx.MsgResponse)(nil),
		&MsgDepositResponse{}, &MsgWithdrawResponse{}, &MsgSwapExactForTokensResponse{}, &MsgSwapForExactTokensResponse{},
	)
}

func init() {
	RegisterLegacyAminoCodec(authzcodec.Amino)
}
