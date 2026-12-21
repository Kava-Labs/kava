package types

// NewGenesisState creates a new genesis state for the savings module
func NewGenesisState(deposits Deposits) GenesisState {
	return GenesisState{Deposits: deposits}
}

// DefaultGenesisState defines the default genesis state for Savings.
func DefaultGenesisState() GenesisState {
	return NewGenesisState(Deposits{})
}

// Validate performs basic validation of genesis data returning an
// error for any failed validation criteria.
func (gs GenesisState) Validate() error {
	return gs.Deposits.Validate()
}
