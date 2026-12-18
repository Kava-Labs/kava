package types

const (
	// module name
	ModuleName = "community"

	// ModuleAccountName is the name of the module's account
	ModuleAccountName = ModuleName

	// StoreKey Top level store key where all module items will be stored
	StoreKey = ModuleName

	// RouterKey is the top-level router key for the module
	RouterKey = ModuleName

	// Query endpoints supported by community
	QueryBalance = "balance"
)

// key prefixes for store
var (
	ParamsKey              = []byte{0x01}
	StakingRewardsStateKey = []byte{0x02}
)
