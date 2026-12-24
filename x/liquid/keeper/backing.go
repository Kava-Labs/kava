package keeper

import (
	"fmt"
	"strings"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/kava-labs/kava/x/liquid/types"
)

// BackingRepair prices one historical share shortfall at the current validator
// exchange rate. Principal is in whole units of the staking denomination.
type BackingRepair struct {
	Supply    sdk.Coin
	Validator staking.Validator
	Shares    sdk.Dec
	Principal sdkmath.Int
}

// PlanBackingRepair reads outstanding Bank supply, including wallet balances
// and deposits with no Earn vault. Each base unit needs one share on its own
// validator. Excess shares cannot offset a shortfall on another validator.
func (k Keeper) PlanBackingRepair(ctx sdk.Context) ([]BackingRepair, sdkmath.Int, error) {
	var supply sdk.Coins
	k.bankKeeper.IterateTotalSupply(ctx, func(coin sdk.Coin) bool {
		if strings.HasPrefix(coin.Denom, k.derivativeDenom+types.DenomSeparator) {
			supply = append(supply, coin)
		}
		return false
	})

	var repairs []BackingRepair
	total := sdkmath.ZeroInt()
	if len(supply) == 0 {
		return nil, total, nil
	}
	acc, err := k.moduleAccount(ctx)
	if err != nil {
		return nil, sdkmath.Int{}, err
	}
	if acc == nil {
		return nil, sdkmath.Int{}, fmt.Errorf("missing Liquid account with outstanding supply")
	}
	if err := validatePermissions(acc.Permissions); err != nil {
		return nil, sdkmath.Int{}, err
	}
	backer := acc.GetAddress()
	for _, coin := range supply.Sort() {
		addr, err := types.ParseLiquidStakingTokenDenom(coin.Denom)
		if err != nil || coin.Denom != k.GetLiquidStakingTokenDenom(addr) {
			return nil, sdkmath.Int{}, fmt.Errorf("invalid bKAVA denomination %s", coin.Denom)
		}
		v, found := k.stakingKeeper.GetValidator(ctx, addr)
		if !found || v.OperatorAddress != addr.String() || (!v.IsBonded() && !v.IsUnbonding() && !v.IsUnbonded()) {
			return nil, sdkmath.Int{}, fmt.Errorf("%s: invalid validator", coin.Denom)
		}
		d, found := k.stakingKeeper.GetDelegation(ctx, backer, addr)
		if !found {
			return nil, sdkmath.Int{}, fmt.Errorf("%s: missing Liquid delegation", coin.Denom)
		}
		if d.DelegatorAddress != backer.String() || d.ValidatorAddress != v.OperatorAddress ||
			!v.Tokens.IsPositive() || !d.Shares.IsPositive() || d.Shares.GT(v.DelegatorShares) {
			return nil, sdkmath.Int{}, fmt.Errorf("%s: invalid Liquid backing", coin.Denom)
		}
		missing := sdk.NewDecFromInt(coin.Amount).Sub(d.Shares)
		if !missing.IsPositive() {
			continue
		}

		// SharesFromTokens truncates at 18 places. Round the inverse up
		// before taking the ceiling, even for a sub-precision remainder.
		cost := v.TokensFromSharesRoundUp(missing).Ceil().TruncateInt()
		total = total.Add(cost)
		repairs = append(repairs, BackingRepair{Supply: coin, Validator: v, Shares: d.Shares, Principal: cost})
	}
	return repairs, total, nil
}
