package types_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	sdkmath "cosmossdk.io/math"
	"github.com/kava-labs/kava/x/community/types"
)

type paramTestCase struct {
	name        string
	params      types.Params
	expectedErr string
}

var paramTestCases = []paramTestCase{
	{
		name:   "default params are valid",
		params: types.DefaultParams(),
	},
	{
		name:   "only the live rate is required",
		params: types.Params{StakingRewardsPerSecond: sdkmath.LegacyNewDec(1000)},
	},
	{
		name:        "nil rewards per second",
		params:      types.Params{},
		expectedErr: "StakingRewardsPerSecond should not be nil",
	},
	{
		name:        "negative rewards per second",
		params:      types.Params{StakingRewardsPerSecond: sdkmath.LegacyNewDec(-5)},
		expectedErr: "StakingRewardsPerSecond should not be negative",
	},
}

func TestParamsValidate(t *testing.T) {
	for _, tc := range paramTestCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.params.Validate()

			if tc.expectedErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.expectedErr)
			}
		})
	}
}
