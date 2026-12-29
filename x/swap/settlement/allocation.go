// Package settlement calculates returns from the opening balances of Swap pools.
package settlement

import (
	"bytes"
	"cmp"
	"fmt"
	"math/big"
	"slices"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/x/swap/types"
)

// Allocation is one owner's share of a pool. Both coins keep their original
// denominations even when one or both amounts round to zero.
type Allocation struct {
	PoolID  string
	Owner   sdk.AccAddress
	Shares  sdkmath.Int
	AmountA sdk.Coin
	AmountB sdk.Coin
}

// AllocatePool divides each reserve independently among all recorded owners.
// Results are ordered by ascending raw address, also the tie-break for equal
// remainders. No position is removed before pricing the others.
func AllocatePool(pool types.PoolRecord, shares types.ShareRecords) ([]Allocation, error) {
	for _, n := range []sdkmath.Int{pool.TotalShares, pool.ReservesA.Amount, pool.ReservesB.Amount} {
		if n.IsNil() || n.BigInt().BitLen() > sdkmath.MaxBitLen {
			return nil, fmt.Errorf("pool %q: missing or out-of-range shares or reserves", pool.PoolID)
		}
	}
	if err := pool.Validate(); err != nil {
		return nil, fmt.Errorf("invalid pool: %w", err)
	}

	owners := slices.Clone(shares)
	slices.SortFunc(owners, func(a, b types.ShareRecord) int {
		return bytes.Compare(a.Depositor, b.Depositor)
	})
	remaining := pool.TotalShares
	for i, s := range owners {
		if s.PoolID != pool.PoolID {
			return nil, fmt.Errorf("pool %s: unexpected shares for %q", pool.PoolID, s.PoolID)
		}
		if err := sdk.VerifyAddressFormat(s.Depositor); err != nil {
			return nil, fmt.Errorf("pool %s depositor: %w", pool.PoolID, err)
		}
		if i > 0 && bytes.Equal(s.Depositor, owners[i-1].Depositor) {
			return nil, fmt.Errorf("pool %s: duplicate depositor %X", pool.PoolID, s.Depositor)
		}
		if s.SharesOwned.IsNil() || !s.SharesOwned.IsPositive() || s.SharesOwned.GT(remaining) {
			return nil, fmt.Errorf("pool %s: invalid shares for %X", pool.PoolID, s.Depositor)
		}
		remaining = remaining.Sub(s.SharesOwned)
	}
	if !remaining.IsZero() {
		return nil, fmt.Errorf("pool %s: %s shares unaccounted for", pool.PoolID, remaining)
	}

	a := splitReserve(pool.ReservesA, pool.TotalShares, owners)
	b := splitReserve(pool.ReservesB, pool.TotalShares, owners)
	out := make([]Allocation, len(owners))
	for i, s := range owners {
		out[i] = Allocation{
			PoolID: pool.PoolID, Owner: bytes.Clone(s.Depositor), Shares: s.SharesOwned,
			AmountA: a[i], AmountB: b[i],
		}
	}
	return out, nil
}

// splitReserve uses the largest remainder method. The owners must be in
// address order and their shares must sum to total.
func splitReserve(reserve sdk.Coin, total sdkmath.Int, owners types.ShareRecords) []sdk.Coin {
	type remainder struct {
		index int
		value *big.Int
	}
	coins := make([]sdk.Coin, len(owners))
	rank := make([]remainder, len(owners))
	amount, denominator := reserve.Amount.BigInt(), total.BigInt()
	left := reserve.Amount
	for i, s := range owners {
		// The product can exceed the SDK integer limit. Each quotient is
		// bounded by the original reserve.
		product := new(big.Int).Mul(amount, s.SharesOwned.BigInt())
		q, r := product.QuoRem(product, denominator, new(big.Int))
		coins[i] = sdk.NewCoin(reserve.Denom, sdkmath.NewIntFromBigInt(q))
		left = left.Sub(coins[i].Amount)
		rank[i] = remainder{index: i, value: r}
	}

	slices.SortFunc(rank, func(a, b remainder) int {
		return cmp.Or(b.value.Cmp(a.value), cmp.Compare(a.index, b.index))
	})
	// Each fractional part is less than one, so fewer than len(owners)
	// whole units remain. Each winner receives exactly one extra unit.
	for _, winner := range rank[:left.Int64()] {
		coin := &coins[winner.index]
		coin.Amount = coin.Amount.AddRaw(1)
	}
	return coins
}
