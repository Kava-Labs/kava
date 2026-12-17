package keeper

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	v2 "github.com/kava-labs/kava/x/community/migrations/v2"
	v3 "github.com/kava-labs/kava/x/community/migrations/v3"
)

// Migrator is a struct for handling in-place store migrations.
type Migrator struct {
	keeper Keeper
}

// NewMigrator returns a new Migrator.
func NewMigrator(keeper Keeper) Migrator {
	return Migrator{
		keeper: keeper,
	}
}

// Migrate1to2 migrates from version 1 to 2.
func (m Migrator) Migrate1to2(ctx sdk.Context) error {
	return v2.Migrate(
		ctx,
		ctx.KVStore(m.keeper.key),
		m.keeper.cdc,
	)
}

// Migrate2to3 removes the one-time inflation switch from Community parameters.
func (m Migrator) Migrate2to3(ctx sdk.Context) error {
	if err := v3.MigrateStore(ctx.KVStore(m.keeper.key), m.keeper.cdc); err != nil {
		return fmt.Errorf("migrate community from version 2 to 3: %w", err)
	}
	return nil
}
