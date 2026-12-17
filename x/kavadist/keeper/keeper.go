package keeper

import (
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/x/kavadist/types"
)

// Keeper serves balance queries and community pool multi-spend proposals.
type Keeper struct {
	bankKeeper       types.BankKeeper
	moduleAddress    sdk.AccAddress
	distKeeper       types.DistKeeper
	blacklistedAddrs map[string]bool
}

func NewKeeper(
	bk types.BankKeeper, ak types.AccountKeeper, dk types.DistKeeper, blacklistedAddrs map[string]bool,
) Keeper {
	return Keeper{
		bankKeeper:       bk,
		moduleAddress:    ak.GetModuleAddress(types.KavaDistMacc),
		distKeeper:       dk,
		blacklistedAddrs: blacklistedAddrs,
	}
}
