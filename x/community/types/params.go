package types

import (
	"fmt"

	sdkmath "cosmossdk.io/math"
)

// DefaultStakingRewardsPerSecond is zero until configured.
var DefaultStakingRewardsPerSecond = sdkmath.LegacyZeroDec()

// NewParams builds the parameters for Community staking rewards.
func NewParams(stakingRewardsPerSecond sdkmath.LegacyDec) Params {
	return Params{StakingRewardsPerSecond: stakingRewardsPerSecond}
}

// DefaultParams returns default params.
func DefaultParams() Params {
	return NewParams(DefaultStakingRewardsPerSecond)
}

// Validate checks the staking reward rate.
func (p Params) Validate() error {
	return validateDecNotNilNonNegative(p.StakingRewardsPerSecond, "StakingRewardsPerSecond")
}

func validateDecNotNilNonNegative(value sdkmath.LegacyDec, name string) error {
	if value.IsNil() {
		return fmt.Errorf("%s should not be nil", name)
	}

	if value.IsNegative() {
		return fmt.Errorf("%s should not be negative: %s", name, value)
	}

	return nil
}
