package keeper

import (
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// Enumerate small vaults in the smallest representable share units. Try
// every possible debit to find the minimum that pays the exact amount.
func TestWithdrawalShares(t *testing.T) {
	shares := func(n int64) sdk.Dec { return sdk.NewDecWithPrec(n, sdk.Precision) }
	minimum := func(amount, assets, supply, owned int64) int64 {
		for n := int64(1); n <= owned; n++ {
			if n*assets/supply == amount {
				return n
			}
		}
		return 0
	}
	for assets := int64(1); assets <= 16; assets++ {
		for supply := int64(1); supply <= 16; supply++ {
			for owned := int64(0); owned <= supply; owned++ {
				for amount := int64(1); amount <= assets+1; amount++ {
					debit, err := withdrawalShares(sdkmath.NewInt(amount), sdkmath.NewInt(assets), shares(supply), shares(owned))
					want := minimum(amount, assets, supply, owned)
					if (want == 0) != (err != nil) || (err == nil && !debit.Equal(shares(want))) {
						t.Fatalf("assets=%d supply=%d owned=%d amount=%d: want debit %d or error if zero, got %v, %v",
							assets, supply, owned, amount, want, debit, err)
					}
				}
			}
		}
	}
}
