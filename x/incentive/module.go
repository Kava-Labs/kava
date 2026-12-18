// Package incentive keeps the module identity and migration for retired rewards.
package incentive

import (
	"encoding/json"
	"fmt"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	storetypes "github.com/cosmos/cosmos-sdk/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/grpc-ecosystem/grpc-gateway/runtime"
	"github.com/spf13/cobra"

	v2 "github.com/kava-labs/kava/x/incentive/migrations/v2"
	"github.com/kava-labs/kava/x/incentive/types"
)

// ConsensusVersion 2 closes outstanding claims and removes reward accounting.
const ConsensusVersion = 2

var _ module.AppModule = AppModule{}

// AppModuleBasic retains historical transaction decoding and empty genesis.
type AppModuleBasic struct{}

func (AppModuleBasic) Name() string { return types.ModuleName }

func (AppModuleBasic) RegisterLegacyAminoCodec(cdc *codec.LegacyAmino) {
	types.RegisterLegacyAminoCodec(cdc)
}

func (AppModuleBasic) RegisterInterfaces(registry codectypes.InterfaceRegistry) {
	types.RegisterInterfaces(registry)
}

func (AppModuleBasic) DefaultGenesis(cdc codec.JSONCodec) json.RawMessage {
	return cdc.MustMarshalJSON(&types.GenesisState{})
}

func (AppModuleBasic) ValidateGenesis(cdc codec.JSONCodec, _ client.TxEncodingConfig, bz json.RawMessage) error {
	if err := cdc.UnmarshalJSON(bz, &types.GenesisState{}); err != nil {
		return fmt.Errorf("failed to unmarshal %s genesis state: %w", types.ModuleName, err)
	}
	return nil
}

func (AppModuleBasic) RegisterGRPCGatewayRoutes(client.Context, *runtime.ServeMux) {}
func (AppModuleBasic) GetTxCmd() *cobra.Command                                    { return nil }
func (AppModuleBasic) GetQueryCmd() *cobra.Command                                 { return nil }

// AppModule keeps the store mounted for in-place upgrades from v1.
type AppModule struct {
	AppModuleBasic
	storeKey, paramsKey storetypes.StoreKey
}

func NewAppModule(storeKey, paramsKey storetypes.StoreKey) AppModule {
	return AppModule{storeKey: storeKey, paramsKey: paramsKey}
}

func (AppModule) ConsensusVersion() uint64 { return ConsensusVersion }

func (am AppModule) RegisterServices(cfg module.Configurator) {
	if err := cfg.RegisterMigration(types.ModuleName, 1, func(ctx sdk.Context) error {
		return v2.Migrate(ctx.KVStore(am.storeKey), ctx.KVStore(am.paramsKey))
	}); err != nil {
		panic(fmt.Errorf("register incentive migration from version 1 to 2: %w", err))
	}
}

func (AppModule) InitGenesis(_ sdk.Context, cdc codec.JSONCodec, gs json.RawMessage) []abci.ValidatorUpdate {
	cdc.MustUnmarshalJSON(gs, &types.GenesisState{})
	return []abci.ValidatorUpdate{}
}

func (am AppModule) ExportGenesis(_ sdk.Context, cdc codec.JSONCodec) json.RawMessage {
	return am.DefaultGenesis(cdc)
}
