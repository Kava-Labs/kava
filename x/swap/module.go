// Package swap keeps the module identity and migration for retired Swap pools.
package swap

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

	v2 "github.com/kava-labs/kava/x/swap/migrations/v2"
	"github.com/kava-labs/kava/x/swap/types"
)

// ConsensusVersion 2 removes the last parameters after all liquidity has been returned.
const ConsensusVersion = v2.Version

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
	bank                types.BankKeeper
	accounts            types.AccountKeeper
}

func NewAppModule(
	storeKey, paramsKey storetypes.StoreKey, accounts types.AccountKeeper, bank types.BankKeeper,
) AppModule {
	return AppModule{storeKey: storeKey, paramsKey: paramsKey, accounts: accounts, bank: bank}
}

func (AppModule) ConsensusVersion() uint64 { return ConsensusVersion }

func (am AppModule) RegisterServices(cfg module.Configurator) {
	if err := cfg.RegisterMigration(types.ModuleName, 1, func(ctx sdk.Context) error {
		return v2.Migrate(ctx, ctx.KVStore(am.storeKey), ctx.KVStore(am.paramsKey), am.accounts, am.bank)
	}); err != nil {
		panic(fmt.Errorf("register swap migration from version 1 to 2: %w", err))
	}
}

func (am AppModule) InitGenesis(ctx sdk.Context, cdc codec.JSONCodec, gs json.RawMessage) []abci.ValidatorUpdate {
	cdc.MustUnmarshalJSON(gs, &types.GenesisState{})
	acc := am.accounts.GetModuleAccount(ctx, types.ModuleName)
	if acc == nil || acc.GetName() != types.ModuleName {
		panic("missing or invalid Swap module account")
	}
	if err := am.accounts.ValidatePermissions(acc); err != nil {
		panic(fmt.Errorf("%s: %w", types.ModuleName, err))
	}
	if balance := am.bank.GetAllBalances(ctx, acc.GetAddress()); !balance.Empty() {
		panic(fmt.Errorf("unexpected Swap genesis balance %s", balance))
	}
	return []abci.ValidatorUpdate{}
}

func (am AppModule) ExportGenesis(_ sdk.Context, cdc codec.JSONCodec) json.RawMessage {
	return am.DefaultGenesis(cdc)
}
