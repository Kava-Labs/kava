package query_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	minttypes "github.com/cosmos/cosmos-sdk/x/mint/types"
	feemarkettypes "github.com/evmos/ethermint/x/feemarket/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/kava-labs/kava/app"
	"github.com/kava-labs/kava/client/grpc/query"
)

type mintServer struct {
	minttypes.UnimplementedQueryServer
}

func (mintServer) Inflation(
	context.Context, *minttypes.QueryInflationRequest,
) (*minttypes.QueryInflationResponse, error) {
	return &minttypes.QueryInflationResponse{Inflation: sdk.NewDecWithPrec(12, 2)}, nil
}

type feemarketServer struct {
	feemarkettypes.UnimplementedQueryServer
}

func (feemarketServer) BaseFee(
	context.Context, *feemarkettypes.QueryBaseFeeRequest,
) (*feemarkettypes.QueryBaseFeeResponse, error) {
	fee := sdk.NewInt(123)
	return &feemarkettypes.QueryBaseFeeResponse{BaseFee: &fee}, nil
}

func TestQueryClientDecodesSDKNumbers(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	serverCodec := codec.NewProtoCodec(app.MakeEncodingConfig().InterfaceRegistry)
	server := grpc.NewServer(grpc.ForceServerCodec(serverCodec.GRPCCodec()))
	minttypes.RegisterQueryServer(server, &mintServer{})
	feemarkettypes.RegisterQueryServer(server, &feemarketServer{})
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		require.NoError(t, <-done)
	})

	client, err := query.NewQueryClient("http://" + listener.Addr().String())
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	inflation, err := client.Mint.Inflation(ctx, &minttypes.QueryInflationRequest{})
	require.NoError(t, err)
	require.Equal(t, sdk.NewDecWithPrec(12, 2), inflation.Inflation)
	fee, err := client.Feemarket.BaseFee(ctx, &feemarkettypes.QueryBaseFeeRequest{})
	require.NoError(t, err)
	require.NotNil(t, fee.BaseFee)
	require.Equal(t, sdk.NewInt(123), *fee.BaseFee)
}
