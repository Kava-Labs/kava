// Package testutil builds pre-retirement Swap fixtures without a live keeper.
package testutil

import (
	"github.com/cosmos/cosmos-sdk/codec"
	storetypes "github.com/cosmos/cosmos-sdk/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	v1 "github.com/kava-labs/kava/x/swap/legacy/v1"
)

// Records writes raw v1 state, including malformed records for negative tests.
type Records struct {
	Key   storetypes.StoreKey
	Codec codec.BinaryCodec
}

func (r Records) SetPool(ctx sdk.Context, p v1.PoolRecord) {
	ctx.KVStore(r.Key).Set(v1.PoolKey(p.PoolID), r.Codec.MustMarshal(&p))
}

func (r Records) SetShare(ctx sdk.Context, s v1.ShareRecord) {
	ctx.KVStore(r.Key).Set(v1.ShareKey(s.Depositor, s.PoolID), r.Codec.MustMarshal(&s))
}
