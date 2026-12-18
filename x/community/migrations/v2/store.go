package v2

import (
	"fmt"

	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	storetypes "github.com/cosmos/cosmos-sdk/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	legacy "github.com/kava-labs/kava/x/community/migrations/internal/v2"
	"github.com/kava-labs/kava/x/community/types"
)

// Migrate initializes the original v2 parameters, including the one-time switch.
func Migrate(_ sdk.Context, store storetypes.KVStore, cdc codec.BinaryCodec) error {
	params := legacy.Params{
		StakingRewardsPerSecond:               sdkmath.LegacyZeroDec(),
		UpgradeTimeSetStakingRewardsPerSecond: sdkmath.LegacyZeroDec(),
	}
	bz, err := cdc.Marshal(&params)
	if err != nil {
		return fmt.Errorf("encode v2 community parameters: %w", err)
	}
	store.Set(types.ParamsKey, bz)
	return nil
}
