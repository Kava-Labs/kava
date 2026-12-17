package types

import (
	"fmt"
	"time"

	sdkmath "cosmossdk.io/math"
)

// DefaultStakingRewardsPerSecond is zero until configured.
var DefaultStakingRewardsPerSecond = sdkmath.LegacyZeroDec()

// NewParams builds parameters using the legacy wire format. Only
// stakingRewardsPerSecond can be nonzero in current governance updates.
func NewParams(
	upgradeTime time.Time,
	stakingRewardsPerSecond sdkmath.LegacyDec,
	upgradeTimeSetStakingRewardsPerSecond sdkmath.LegacyDec,
) Params {
	return Params{
		UpgradeTimeDisableInflation:           upgradeTime,
		StakingRewardsPerSecond:               stakingRewardsPerSecond,
		UpgradeTimeSetStakingRewardsPerSecond: upgradeTimeSetStakingRewardsPerSecond,
	}
}

// DefaultParams returns default params
func DefaultParams() Params {
	return NewParams(time.Time{}, DefaultStakingRewardsPerSecond, sdkmath.LegacyZeroDec())
}

// WithoutInflationSwitch normalizes legacy parameters on import and migration.
// Keep both fields in the wire format for existing clients.
func (p Params) WithoutInflationSwitch() Params {
	p.UpgradeTimeDisableInflation = time.Time{}
	p.UpgradeTimeSetStakingRewardsPerSecond = sdkmath.LegacyZeroDec()
	return p
}

// Validate checks the current parameters, including governance updates.
func (p Params) Validate() error {
	if err := validateDecNotNilNonNegative(p.StakingRewardsPerSecond, "StakingRewardsPerSecond"); err != nil {
		return err
	}

	if !p.UpgradeTimeDisableInflation.IsZero() {
		return fmt.Errorf("the inflation switch is retired, upgrade_time_disable_inflation must be zero")
	}
	if !p.UpgradeTimeSetStakingRewardsPerSecond.IsNil() && !p.UpgradeTimeSetStakingRewardsPerSecond.IsZero() {
		return fmt.Errorf("the inflation switch is retired, upgrade_time_set_staking_rewards_per_second must be zero")
	}

	return nil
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
