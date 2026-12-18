package kavadist

import (
	"encoding/json"
	"fmt"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	storetypes "github.com/cosmos/cosmos-sdk/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/grpc-ecosystem/grpc-gateway/runtime"
	"github.com/spf13/cobra"

	v2 "github.com/kava-labs/kava/x/kavadist/migrations/v2"
	"github.com/kava-labs/kava/x/kavadist/types"
)

// ConsensusVersion 2 retires inflation and removes the minter permission.
const ConsensusVersion = 2

var (
	_ module.AppModule      = AppModule{}
	_ module.AppModuleBasic = AppModuleBasic{}
)

// ----------------------------------------------------------------------------
// AppModuleBasic
// ----------------------------------------------------------------------------

// AppModuleBasic app module basics object
type AppModuleBasic struct{}

func NewAppModuleBasic() AppModuleBasic {
	return AppModuleBasic{}
}

// Name get module name
func (AppModuleBasic) Name() string {
	return types.ModuleName
}

// Registers legacy amino codec
func (AppModuleBasic) RegisterLegacyAminoCodec(cdc *codec.LegacyAmino) {
	types.RegisterLegacyAminoCodec(cdc)
}

// RegisterInterfaces registers the module's interface types
func (a AppModuleBasic) RegisterInterfaces(reg cdctypes.InterfaceRegistry) {
	types.RegisterInterfaces(reg)
}

// DefaultGenesis default genesis state
func (AppModuleBasic) DefaultGenesis(cdc codec.JSONCodec) json.RawMessage {
	return cdc.MustMarshalJSON(types.DefaultGenesisState())
}

// ValidateGenesis rejects removed schedules and clock fields.
func (AppModuleBasic) ValidateGenesis(cdc codec.JSONCodec, _ client.TxEncodingConfig, bz json.RawMessage) error {
	var genState types.GenesisState
	if err := cdc.UnmarshalJSON(bz, &genState); err != nil {
		return fmt.Errorf("failed to unmarshal %s genesis state: %w", types.ModuleName, err)
	}
	return nil
}

// KavaDist has no query service. Multi-spend proposals use the governance CLI.
func (AppModuleBasic) RegisterGRPCGatewayRoutes(client.Context, *runtime.ServeMux) {}
func (AppModuleBasic) GetTxCmd() *cobra.Command                                    { return nil }
func (AppModuleBasic) GetQueryCmd() *cobra.Command                                 { return nil }

// ----------------------------------------------------------------------------
// AppModule
// ----------------------------------------------------------------------------

// AppModule implements the AppModule interface for kavadist module.
type AppModule struct {
	AppModuleBasic

	accountKeeper types.AccountKeeper
	storeKey      storetypes.StoreKey
	paramsKey     storetypes.StoreKey
}

// NewAppModule creates a new AppModule object
func NewAppModule(
	accountKeeper types.AccountKeeper, storeKey, paramsKey storetypes.StoreKey,
) AppModule {
	return AppModule{
		AppModuleBasic: NewAppModuleBasic(),
		accountKeeper:  accountKeeper,
		storeKey:       storeKey,
		paramsKey:      paramsKey,
	}
}

// Name returns kavadist module's name.
func (am AppModule) Name() string {
	return am.AppModuleBasic.Name()
}

// RegisterServices registers the migration that retires v1 inflation state.
func (am AppModule) RegisterServices(cfg module.Configurator) {
	if err := cfg.RegisterMigration(types.ModuleName, 1, func(ctx sdk.Context) error {
		return v2.Migrate(ctx, ctx.KVStore(am.storeKey), ctx.KVStore(am.paramsKey), am.accountKeeper)
	}); err != nil {
		panic(fmt.Errorf("register kavadist migration from version 1 to 2: %w", err))
	}
}

// RegisterInvariants registers kavadist module's invariants.
func (am AppModule) RegisterInvariants(_ sdk.InvariantRegistry) {}

// InitGenesis creates both module accounts and checks accounts restored by x/auth.
func (am AppModule) InitGenesis(ctx sdk.Context, cdc codec.JSONCodec, gs json.RawMessage) []abci.ValidatorUpdate {
	var genState types.GenesisState
	cdc.MustUnmarshalJSON(gs, &genState)

	for _, name := range []string{types.KavaDistMacc, types.FundModuleAccount} {
		acc := am.accountKeeper.GetModuleAccount(ctx, name)
		if acc == nil || acc.GetName() != name {
			panic(fmt.Sprintf("missing or invalid %s module account", name))
		}
		if err := am.accountKeeper.ValidatePermissions(acc); err != nil {
			panic(fmt.Errorf("%s: %w", name, err))
		}
	}
	return []abci.ValidatorUpdate{}
}

// ExportGenesis returns the empty KavaDist genesis. Auth and Bank export the accounts and balances.
func (am AppModule) ExportGenesis(_ sdk.Context, cdc codec.JSONCodec) json.RawMessage {
	return am.DefaultGenesis(cdc)
}

// ConsensusVersion implements ConsensusVersion.
func (AppModule) ConsensusVersion() uint64 { return ConsensusVersion }
