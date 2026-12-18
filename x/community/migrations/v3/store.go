package v3

import (
	"fmt"

	"github.com/cosmos/cosmos-sdk/codec"
	storetypes "github.com/cosmos/cosmos-sdk/store/types"

	legacy "github.com/kava-labs/kava/x/community/migrations/internal/v2"
	"github.com/kava-labs/kava/x/community/types"
)

// MigrateStore clears the retired switch without changing the live payout rate
// or touching the accumulation time and fractional rewards in staking state.
func MigrateStore(store storetypes.KVStore, cdc codec.BinaryCodec) error {
	bz := store.Get(types.ParamsKey)
	if bz == nil {
		return fmt.Errorf("missing community parameters")
	}
	var old legacy.Params
	if err := cdc.Unmarshal(bz, &old); err != nil {
		return fmt.Errorf("decode community parameters: %w", err)
	}
	params := types.NewParams(old.StakingRewardsPerSecond)
	if err := params.Validate(); err != nil {
		return fmt.Errorf("validate community parameters: %w", err)
	}
	bz, err := cdc.Marshal(&params)
	if err != nil {
		return fmt.Errorf("encode community parameters: %w", err)
	}
	store.Set(types.ParamsKey, bz)
	return nil
}
