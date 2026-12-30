package committee

import (
	"fmt"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	bep3 "github.com/kava-labs/kava/x/bep3/types"
	"github.com/kava-labs/kava/x/committee/types"
	incentive "github.com/kava-labs/kava/x/incentive/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
	savings "github.com/kava-labs/kava/x/savings/types"
	swap "github.com/kava-labs/kava/x/swap/types"
)

func (am AppModule) migrate1to2(ctx sdk.Context) error {
	return am.removeParamPermissions(ctx, kavadist.ModuleName)
}

func (am AppModule) migrate2to3(ctx sdk.Context) error {
	return am.removeParamPermissions(ctx, incentive.ModuleName)
}

func (am AppModule) migrate3to4(ctx sdk.Context) error {
	return am.removeParamPermissions(ctx, savings.ModuleName)
}

func (am AppModule) migrate4to5(ctx sdk.Context) error {
	return am.removeParamPermissions(ctx, bep3.ModuleName)
}

func (am AppModule) migrate5to6(ctx sdk.Context) error {
	if err := am.keeper.RetireTokenCommittees(ctx, am.bankKeeper); err != nil {
		return fmt.Errorf("retire token committees: %w", err)
	}
	return nil
}

func (am AppModule) migrate6to7(ctx sdk.Context) error {
	return am.removeParamPermissions(ctx, swap.ModuleName)
}

// Change only the committees that could edit the retired parameter subspace.
// GetCommittees closes the store iterator before we write any changes.
func (am AppModule) removeParamPermissions(ctx sdk.Context, subspace string) error {
	for _, com := range am.keeper.GetCommittees(ctx) {
		if permissions, changed := withoutParamSubspace(com, subspace); changed {
			com.SetPermissions(permissions)
			am.keeper.SetCommittee(ctx, com)
		}
	}
	return nil
}

// Keep the order of all other permissions and rules. A permission may have
// multiple rules for the same key. Do not mutate the cached protobuf Any.
func withoutParamSubspace(com types.Committee, subspace string) ([]types.Permission, bool) {
	permissions := com.GetPermissions()
	kept := make([]types.Permission, 0, len(permissions))
	changed := false
	for _, permission := range permissions {
		if p, ok := permission.(*types.ParamsChangePermission); ok {
			rules := slices.DeleteFunc(slices.Clone(p.AllowedParamsChanges), func(rule types.AllowedParamsChange) bool {
				return rule.Subspace == subspace
			})
			if len(rules) != len(p.AllowedParamsChanges) {
				changed = true
				if len(rules) == 0 {
					continue
				}
				permission = &types.ParamsChangePermission{AllowedParamsChanges: rules}
			}
		}
		kept = append(kept, permission)
	}
	return kept, changed
}
