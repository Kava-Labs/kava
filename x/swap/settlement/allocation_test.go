package settlement_test

import (
	"bytes"
	"math/big"
	"math/rand"
	"slices"
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	v1 "github.com/kava-labs/kava/x/swap/legacy/v1"
	"github.com/kava-labs/kava/x/swap/settlement"
)

func poolAndShares(a, b int64, weights ...int64) (v1.PoolRecord, v1.ShareRecords) {
	total := sdkmath.ZeroInt()
	shares := make(v1.ShareRecords, len(weights))
	for i, weight := range weights {
		addr := sdk.AccAddress(bytes.Repeat([]byte{byte(i + 1)}, 20))
		shares[i] = v1.NewShareRecord(addr, "hard:usdx", sdkmath.NewInt(weight))
		total = total.AddRaw(weight)
	}
	reserves := sdk.NewCoins(sdk.NewInt64Coin("hard", a), sdk.NewInt64Coin("usdx", b))
	return v1.NewPoolRecord(reserves, total), shares
}

func TestAllocatePool(t *testing.T) {
	for _, tc := range []struct {
		name    string
		a, b    int64
		weights []int64
		want    [][2]int64
	}{
		{"single owner", 5, 9, []int64{7}, [][2]int64{{5, 9}}},
		{"exact", 12, 15, []int64{2, 1}, [][2]int64{{8, 10}, {4, 5}}},
		{"different winners per asset", 7, 5, []int64{1, 2, 3}, [][2]int64{{1, 1}, {2, 2}, {4, 2}}},
		{"ties and zero amounts", 1, 2, []int64{1, 1, 1}, [][2]int64{{1, 1}, {0, 1}, {0, 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, shares := poolAndShares(tc.a, tc.b, tc.weights...)
			want := make([]settlement.Allocation, len(shares))
			for i, pair := range tc.want {
				want[i] = settlement.Allocation{
					PoolID: pool.PoolID, Owner: shares[i].Depositor, Shares: shares[i].SharesOwned,
					AmountA: sdk.NewInt64Coin("hard", pair[0]), AmountB: sdk.NewInt64Coin("usdx", pair[1]),
				}
			}
			slices.Reverse(shares)
			got, err := settlement.AllocatePool(pool, shares)
			require.NoError(t, err)
			require.Equal(t, want, got)
			original, input := poolAndShares(tc.a, tc.b, tc.weights...)
			slices.Reverse(input)
			require.Equal(t, original, pool)
			require.Equal(t, input, shares)
		})
	}
}

func TestAllocatePoolInvalid(t *testing.T) {
	// Construct an out-of-range value that ordinary SDK decoding would reject.
	oversized := sdkmath.ZeroInt()
	oversized.BigIntMut().SetBit(oversized.BigIntMut(), sdkmath.MaxBitLen, 1)
	for _, tc := range []struct {
		name   string
		change func(*v1.PoolRecord, v1.ShareRecords)
	}{
		{"empty pool ID", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.PoolID = "" }},
		{"reversed pool ID", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.PoolID = "usdx:hard" }},
		{"duplicate denom", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.PoolID = "hard:hard" }},
		{"invalid denom", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.PoolID = "a:usdx" }},
		{"mismatched reserve", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.ReservesB.Denom = "bnb" }},
		{"missing reserve", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.ReservesA.Amount = sdkmath.Int{} }},
		{"oversized reserve", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.ReservesA.Amount = oversized }},
		{"empty reserve", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.ReservesB.Amount = sdkmath.ZeroInt() }},
		{"missing total", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.TotalShares = sdkmath.Int{} }},
		{"oversized total", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.TotalShares = oversized }},
		{"zero total", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.TotalShares = sdkmath.ZeroInt() }},
		{"short shares", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.TotalShares = p.TotalShares.AddRaw(1) }},
		{"excess shares", func(p *v1.PoolRecord, _ v1.ShareRecords) { p.TotalShares = p.TotalShares.SubRaw(1) }},
		{"other pool", func(_ *v1.PoolRecord, s v1.ShareRecords) { s[1].PoolID = "bnb:usdx" }},
		{"duplicate", func(_ *v1.PoolRecord, s v1.ShareRecords) { s[2].Depositor = s[0].Depositor }},
		{"empty address", func(_ *v1.PoolRecord, s v1.ShareRecords) { s[1].Depositor = nil }},
		{"long address", func(_ *v1.PoolRecord, s v1.ShareRecords) { s[2].Depositor = make([]byte, 256) }},
		{"missing shares", func(_ *v1.PoolRecord, s v1.ShareRecords) { s[1].SharesOwned = sdkmath.Int{} }},
		{"zero shares", func(_ *v1.PoolRecord, s v1.ShareRecords) { s[1].SharesOwned = sdkmath.ZeroInt() }},
		{"negative shares", func(_ *v1.PoolRecord, s v1.ShareRecords) { s[1].SharesOwned = sdkmath.NewInt(-1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, shares := poolAndShares(7, 5, 1, 2, 3)
			tc.change(&pool, shares)
			got, err := settlement.AllocatePool(pool, shares)
			require.Error(t, err)
			require.Nil(t, got)
		})
	}
	pool, _ := poolAndShares(7, 5, 1)
	got, err := settlement.AllocatePool(pool, nil)
	require.Error(t, err)
	require.Nil(t, got)
}

// Compute exact quotas and award each remaining unit to the owner furthest
// below quota. The reference input is already in ascending raw address order.
func reference(reserve, total sdkmath.Int, shares v1.ShareRecords) []sdkmath.Int {
	amounts := make([]sdkmath.Int, len(shares))
	deficits := make([]*big.Rat, len(shares))
	left := reserve
	for i, s := range shares {
		quota := new(big.Rat).SetFrac(s.SharesOwned.BigInt(), total.BigInt())
		quota.Mul(quota, new(big.Rat).SetInt(reserve.BigInt()))
		whole := new(big.Int).Quo(quota.Num(), quota.Denom())
		amounts[i] = sdkmath.NewIntFromBigInt(whole)
		deficits[i] = quota.Sub(quota, new(big.Rat).SetInt(whole))
		left = left.Sub(amounts[i])
	}
	for left.IsPositive() {
		best := 0
		for i := range deficits {
			if deficits[i].Cmp(deficits[best]) > 0 {
				best = i
			}
		}
		amounts[best] = amounts[best].AddRaw(1)
		deficits[best].Sub(deficits[best], big.NewRat(1, 1))
		left = left.SubRaw(1)
	}
	return amounts
}

func checkAllocation(t *testing.T, pool v1.PoolRecord, shares v1.ShareRecords, rng *rand.Rand) {
	t.Helper()
	wantA := reference(pool.ReservesA.Amount, pool.TotalShares, shares)
	wantB := reference(pool.ReservesB.Amount, pool.TotalShares, shares)
	ordered, err := settlement.AllocatePool(pool, shares)
	require.NoError(t, err)
	require.Len(t, ordered, len(shares))
	shuffled := slices.Clone(shares)
	rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	got, err := settlement.AllocatePool(pool, shuffled)
	require.NoError(t, err)
	require.Equal(t, ordered, got)
	a, b := sdkmath.ZeroInt(), sdkmath.ZeroInt()
	for i, v := range got {
		require.Equal(t, shares[i].Depositor, v.Owner)
		require.True(t, v.AmountA.Amount.Equal(wantA[i]))
		require.True(t, v.AmountB.Amount.Equal(wantB[i]))
		a = a.Add(v.AmountA.Amount)
		b = b.Add(v.AmountB.Amount)
	}
	require.True(t, pool.ReservesA.Amount.Equal(a))
	require.True(t, pool.ReservesB.Amount.Equal(b))
}

func TestAllocatePoolQuotas(t *testing.T) {
	rng := rand.New(rand.NewSource(27)) //nolint:gosec // Fixed seed for repeatable test inputs.
	// Every three-owner pool with 1..4 shares each and 1..7 units per side.
	for a := int64(1); a <= 7; a++ {
		for b := int64(1); b <= 7; b++ {
			for n := int64(0); n < 64; n++ {
				pool, shares := poolAndShares(a, b, n%4+1, n/4%4+1, n/16+1)
				checkAllocation(t, pool, shares, rng)
			}
		}
	}
	for range 200 {
		weights := make([]int64, rng.Intn(32)+1)
		for i := range weights {
			weights[i] = rng.Int63n(1_000_000) + 1
		}
		pool, shares := poolAndShares(rng.Int63n(1_000_000)+1, rng.Int63n(1_000_000)+1, weights...)
		checkAllocation(t, pool, shares, rng)
	}

	// Exercise products wider than sdkmath.Int and an invalid sum that
	// would overflow if accumulated before checking the remaining shares.
	maxInt := new(big.Int).Lsh(big.NewInt(1), sdkmath.MaxBitLen)
	maximum := sdkmath.NewIntFromBigInt(maxInt.Sub(maxInt, big.NewInt(1)))
	pool, shares := poolAndShares(1, 2, 1, 1)
	pool.TotalShares = maximum
	pool.ReservesA.Amount = maximum
	pool.ReservesB.Amount = maximum.SubRaw(1)
	shares[0].SharesOwned = maximum.SubRaw(1)
	checkAllocation(t, pool, shares, rng)
	shares[1].SharesOwned = sdkmath.NewInt(2)
	got, err := settlement.AllocatePool(pool, shares)
	require.Error(t, err)
	require.Nil(t, got)
}
