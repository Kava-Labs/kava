package types

import "time"

// DefaultGenesisState keeps the original genesis format and timestamp sentinel.
// KavaDist no longer stores schedules or advances a clock.
func DefaultGenesisState() *GenesisState {
	return &GenesisState{
		Params:            DefaultParams(),
		PreviousBlockTime: time.Unix(1, 0).UTC(),
	}
}
