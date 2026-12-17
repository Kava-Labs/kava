package app

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
)

// runV029Upgrade is shared by the rehearsal and the eventual release handler.
// Network-specific plan names and registration belong to the caller.
func (app *App) runV029Upgrade(ctx sdk.Context, from module.VersionMap) (module.VersionMap, error) {
	versions, err := app.mm.RunMigrations(ctx, app.configurator, from)
	if err != nil {
		return nil, fmt.Errorf("run v0.29 module migrations: %w", err)
	}
	return versions, nil
}
