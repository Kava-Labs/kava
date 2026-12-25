package msgservice_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/x/internal/msgservice"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	router "github.com/kava-labs/kava/x/router/types"
)

func TestOnly(t *testing.T) {
	burn := msgservice.Only(liquid.Msg_serviceDesc, "BurnDerivative", "BurnUndelegate")
	require.Len(t, burn.Methods, 2)
	require.Equal(t, "BurnDerivative", burn.Methods[0].MethodName)
	require.Equal(t, "BurnUndelegate", burn.Methods[1].MethodName)
	require.Len(t, liquid.Msg_serviceDesc.Methods, 3)
	require.Equal(t, "MintDerivative", liquid.Msg_serviceDesc.Methods[0].MethodName)

	desc := router.Msg_serviceDesc
	exits := msgservice.Only(desc, "WithdrawBurn", "WithdrawBurnUndelegate")
	require.Len(t, exits.Methods, 2)
	require.Equal(t, "WithdrawBurn", exits.Methods[0].MethodName)
	require.Equal(t, "WithdrawBurnUndelegate", exits.Methods[1].MethodName)
	exits.Methods[0].MethodName = "changed"
	require.Len(t, desc.Methods, 4)
	require.Equal(t, "MintDeposit", desc.Methods[0].MethodName)
	require.Equal(t, "WithdrawBurn", desc.Methods[2].MethodName)
	require.Panics(t, func() { msgservice.Only(desc, "Missing") })
	require.Panics(t, func() { msgservice.Only(desc, "WithdrawBurn", "WithdrawBurn") })
}
