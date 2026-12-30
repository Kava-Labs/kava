// Package settlement calculates owner returns from the opening assets of Earn vaults.
package settlement

import (
	"bytes"
	"cmp"
	"fmt"
	"math/big"
	"slices"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/x/earn/types"
)

// Position is one owner's entire share balance in one vault.
type Position struct {
	Owner  sdk.AccAddress
	Shares types.VaultShare
}

// Allocation retains the opening position even when its return rounds to zero.
type Allocation struct {
	Position
	Amount sdk.Coin
}

// AllocateVault divides one vault's opening assets among all its owners by
// largest remainder. Ascending raw address breaks ties and orders the result.
func AllocateVault(vault types.VaultRecord, assets sdk.Coin, positions []Position) ([]Allocation, error) {
	denom, total := vault.TotalShares.Denom, vault.TotalShares.Amount
	if err := vault.Validate(); err != nil {
		return nil, fmt.Errorf("invalid vault: %w", err)
	}
	if !total.IsInValidRange() || !total.IsPositive() {
		return nil, fmt.Errorf("vault %s: invalid total shares", denom)
	}
	if assets.Denom != denom || assets.Amount.IsNil() || !assets.IsPositive() ||
		assets.Amount.BigInt().BitLen() > sdkmath.MaxBitLen {
		return nil, fmt.Errorf("vault %s: invalid backing assets", denom)
	}

	owners := slices.Clone(positions)
	slices.SortFunc(owners, func(a, b Position) int {
		return bytes.Compare(a.Owner, b.Owner)
	})
	remaining := total
	for i, p := range owners {
		if err := sdk.VerifyAddressFormat(p.Owner); err != nil {
			return nil, fmt.Errorf("vault %s owner: %w", denom, err)
		}
		if i > 0 && bytes.Equal(p.Owner, owners[i-1].Owner) {
			return nil, fmt.Errorf("vault %s: duplicate owner %X", denom, p.Owner)
		}
		shares := p.Shares.Amount
		if p.Shares.Denom != denom || shares.IsNil() || !shares.IsPositive() || shares.GT(remaining) {
			return nil, fmt.Errorf("vault %s: invalid shares for %X", denom, p.Owner)
		}
		remaining = remaining.Sub(shares)
	}
	if !remaining.IsZero() {
		return nil, fmt.Errorf("vault %s: %s shares unaccounted for", denom, remaining)
	}
	return splitVault(assets, total, owners), nil
}

// The owners are in raw address order and their shares sum to total.
func splitVault(assets sdk.Coin, total sdk.Dec, owners []Position) []Allocation {
	type remainder struct {
		index int
		value *big.Int
	}
	rows := make([]Allocation, len(owners))
	rank := make([]remainder, len(owners))
	amount, denominator := assets.Amount.BigInt(), total.BigInt()
	left := assets.Amount
	for i, p := range owners {
		// Both share counts have the same decimal scale. Divide their integer
		// atoms directly so no fractional shares or remainder precision are lost.
		// The product may exceed the SDK coin limit. Each quotient fits.
		product := new(big.Int).Mul(amount, p.Shares.Amount.BigInt())
		q, r := product.QuoRem(product, denominator, new(big.Int))
		p.Owner = bytes.Clone(p.Owner)
		p.Shares.Amount = p.Shares.Amount.Clone()
		rows[i] = Allocation{Position: p, Amount: sdk.NewCoin(assets.Denom, sdkmath.NewIntFromBigInt(q))}
		left = left.Sub(rows[i].Amount.Amount)
		rank[i] = remainder{index: i, value: r}
	}

	slices.SortFunc(rank, func(a, b remainder) int {
		return cmp.Or(b.value.Cmp(a.value), cmp.Compare(a.index, b.index))
	})
	// Each fractional part is less than one, so fewer than len(owners)
	// whole units remain. Each winner receives exactly one additional unit.
	for _, winner := range rank[:left.Int64()] {
		coin := &rows[winner.index].Amount
		coin.Amount = coin.Amount.AddRaw(1)
	}
	return rows
}
