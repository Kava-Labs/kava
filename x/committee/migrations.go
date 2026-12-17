package committee

import (
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/x/committee/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
)

// Change only the committees that could edit the retired parameter subspace.
// GetCommittees closes the store iterator before we write any changes.
func (am AppModule) migrate1to2(ctx sdk.Context) error {
	for _, com := range am.keeper.GetCommittees(ctx) {
		if permissions, changed := withoutKavaDist(com); changed {
			com.SetPermissions(permissions)
			am.keeper.SetCommittee(ctx, com)
		}
	}
	return nil
}

// Keep the order of all other permissions and rules. A permission may have
// multiple rules for the same key. Do not mutate the cached protobuf Any.
func withoutKavaDist(com types.Committee) ([]types.Permission, bool) {
	permissions := com.GetPermissions()
	kept := make([]types.Permission, 0, len(permissions))
	changed := false
	for _, permission := range permissions {
		if p, ok := permission.(*types.ParamsChangePermission); ok {
			rules := slices.DeleteFunc(slices.Clone(p.AllowedParamsChanges), func(rule types.AllowedParamsChange) bool {
				return rule.Subspace == kavadist.ModuleName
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
