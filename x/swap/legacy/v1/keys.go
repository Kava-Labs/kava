package v1

import (
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

var (
	PoolKeyPrefix             = []byte{0x01}
	DepositorPoolSharesPrefix = []byte{0x02}
)

// PoolKey and ShareKey include the v1 store prefixes.
func PoolKey(poolID string) []byte {
	return slices.Concat(PoolKeyPrefix, []byte(poolID))
}

func ShareKey(owner sdk.AccAddress, poolID string) []byte {
	return slices.Concat(DepositorPoolSharesPrefix, []byte(owner), []byte("|"), []byte(poolID))
}
