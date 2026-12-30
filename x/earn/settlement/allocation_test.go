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

	"github.com/kava-labs/kava/x/earn/settlement"
	"github.com/kava-labs/kava/x/earn/types"
)

const denom = "ukava"

func vaultAndOwners(weights ...sdk.Dec) (types.VaultRecord, []settlement.Position) {
	owners := make([]settlement.Position, len(weights))
	total := sdk.ZeroDec()
	for i, weight := range weights {
		owners[i] = settlement.Position{
			Owner:  bytes.Repeat([]byte{byte(8*i + 1)}, 20),
			Shares: types.NewVaultShare(denom, weight),
		}
		total = total.Add(weight)
	}
	return types.NewVaultRecord(denom, total), owners
}

func TestAllocateVault(t *testing.T) {
	for _, tc := range []struct {
		name    string
		assets  int64
		weights []string
		want    []int64
	}{
		{"single owner", 7, []string{"0.000000000000000001"}, []int64{7}},
		{"exact", 9, []string{"0.5", "0.25"}, []int64{6, 3}},
		{"fractional", 7, []string{"2.5", "0.5"}, []int64{6, 1}},
		{"multiple awards", 5, []string{"1", "2", "3"}, []int64{1, 2, 2}},
		{"tie at cutoff", 1, []string{"1", "1", "1"}, []int64{1, 0, 0}},
		{"exact quota and a tie", 2, []string{"1", "1", "2"}, []int64{1, 0, 1}},
		{"one atom breaks tie", 1, []string{"2", "2.000000000000000001"}, []int64{0, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			weights := make([]sdk.Dec, len(tc.weights))
			for i, s := range tc.weights {
				weights[i] = sdk.MustNewDecFromStr(s)
			}
			vault, owners := vaultAndOwners(weights...)
			if len(owners) > 1 {
				// The first two addresses sort in the opposite order in Bech32.
				require.Greater(t, owners[0].Owner.String(), owners[1].Owner.String())
			}
			want := make([]settlement.Allocation, len(owners))
			for i, p := range owners {
				want[i] = settlement.Allocation{Position: p, Amount: sdk.NewInt64Coin(denom, tc.want[i])}
			}
			slices.Reverse(owners)
			assets := sdk.NewInt64Coin(denom, tc.assets)
			got, err := settlement.AllocateVault(vault, assets, owners)
			require.NoError(t, err)
			require.Equal(t, want, got)

			// The input order, owners and shares must remain independent of the result.
			got[0].Owner[0]++
			got[0].Shares.Amount.NegMut()
			original, input := vaultAndOwners(weights...)
			slices.Reverse(input)
			require.Equal(t, original, vault)
			require.Equal(t, input, owners)
			require.Equal(t, sdk.NewInt64Coin(denom, tc.assets), assets)
		})
	}
}

func TestAllocateVaultInvalid(t *testing.T) {
	limit := new(big.Int).Lsh(big.NewInt(1), sdkmath.MaxBitLen)
	tooMany := sdkmath.LegacyNewDecFromBigInt(limit)
	tooMuch := sdk.ZeroInt()
	tooMuch.BigIntMut().Set(limit)

	for _, tc := range []struct {
		name   string
		change func(*types.VaultShare, *sdk.Coin, []settlement.Position)
	}{
		{"invalid denom", func(s *types.VaultShare, a *sdk.Coin, p []settlement.Position) {
			s.Denom, a.Denom, p[0].Shares.Denom, p[1].Shares.Denom = "x", "x", "x", "x"
		}},
		{"missing supply", func(s *types.VaultShare, _ *sdk.Coin, _ []settlement.Position) { s.Amount = sdk.Dec{} }},
		{"zero supply", func(s *types.VaultShare, _ *sdk.Coin, _ []settlement.Position) { s.Amount = sdk.ZeroDec() }},
		{"negative supply", func(s *types.VaultShare, _ *sdk.Coin, _ []settlement.Position) { s.Amount = s.Amount.Neg() }},
		{"oversized supply", func(s *types.VaultShare, _ *sdk.Coin, p []settlement.Position) {
			s.Amount = tooMany
			p[0].Shares.Amount = tooMany.Sub(p[1].Shares.Amount)
		}},
		{"other asset", func(_ *types.VaultShare, a *sdk.Coin, _ []settlement.Position) { a.Denom = "usdx" }},
		{"missing assets", func(_ *types.VaultShare, a *sdk.Coin, _ []settlement.Position) { a.Amount = sdkmath.Int{} }},
		{"zero assets", func(_ *types.VaultShare, a *sdk.Coin, _ []settlement.Position) { a.Amount = sdk.ZeroInt() }},
		{"negative assets", func(_ *types.VaultShare, a *sdk.Coin, _ []settlement.Position) { a.Amount = a.Amount.Neg() }},
		{"oversized assets", func(_ *types.VaultShare, a *sdk.Coin, _ []settlement.Position) { a.Amount = tooMuch }},
		{"other vault", func(_ *types.VaultShare, _ *sdk.Coin, p []settlement.Position) { p[1].Shares.Denom = "usdx" }},
		{"duplicate owner", func(_ *types.VaultShare, _ *sdk.Coin, p []settlement.Position) { p[1].Owner = p[0].Owner }},
		{"empty owner", func(_ *types.VaultShare, _ *sdk.Coin, p []settlement.Position) { p[1].Owner = nil }},
		{"invalid owner", func(_ *types.VaultShare, _ *sdk.Coin, p []settlement.Position) {
			p[1].Owner = make([]byte, 256)
		}},
		{"missing shares", func(_ *types.VaultShare, _ *sdk.Coin, p []settlement.Position) {
			p[1].Shares.Amount = sdk.Dec{}
		}},
		{"zero shares", func(s *types.VaultShare, _ *sdk.Coin, p []settlement.Position) {
			p[0].Shares.Amount, p[1].Shares.Amount = s.Amount, sdk.ZeroDec()
		}},
		{"negative shares", func(_ *types.VaultShare, _ *sdk.Coin, p []settlement.Position) {
			p[0].Shares.Amount = sdk.OneDec().Neg()
		}},
		{"oversized shares", func(_ *types.VaultShare, _ *sdk.Coin, p []settlement.Position) {
			p[1].Shares.Amount = tooMany
		}},
		{"one atom short", func(s *types.VaultShare, _ *sdk.Coin, _ []settlement.Position) {
			s.Amount = s.Amount.Add(sdk.SmallestDec())
		}},
		{"one atom over", func(s *types.VaultShare, _ *sdk.Coin, _ []settlement.Position) {
			s.Amount = s.Amount.Sub(sdk.SmallestDec())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vault, owners := vaultAndOwners(sdk.OneDec(), sdk.NewDec(2))
			assets := sdk.NewInt64Coin(denom, 3)
			tc.change(&vault.TotalShares, &assets, owners)
			got, err := settlement.AllocateVault(vault, assets, owners)
			require.Error(t, err)
			require.Nil(t, got)
		})
	}
	vault, _ := vaultAndOwners(sdk.OneDec())
	got, err := settlement.AllocateVault(vault, sdk.NewInt64Coin(denom, 1), nil)
	require.Error(t, err)
	require.Nil(t, got)
}

// Use exact rational quotas and award each unit to the largest remaining
// deficit. A strict comparison preserves the first raw address on ties.
func checkQuotas(t *testing.T, rng *rand.Rand, assets sdkmath.Int, weights ...sdk.Dec) {
	t.Helper()
	vault, owners := vaultAndOwners(weights...)
	coin := sdk.NewCoin(denom, assets)
	rows, err := settlement.AllocateVault(vault, coin, owners)
	require.NoError(t, err)
	require.Len(t, rows, len(owners))
	want := make([]sdkmath.Int, len(rows))
	deficits := make([]*big.Rat, len(rows))
	left := assets
	for i, p := range owners {
		quota := new(big.Rat).SetFrac(p.Shares.Amount.BigInt(), vault.TotalShares.Amount.BigInt())
		quota.Mul(quota, new(big.Rat).SetInt(assets.BigInt()))
		whole := new(big.Int).Quo(quota.Num(), quota.Denom())
		want[i] = sdkmath.NewIntFromBigInt(whole)
		deficits[i] = quota.Sub(quota, new(big.Rat).SetInt(whole))
		left = left.Sub(want[i])
	}
	for left.IsPositive() {
		best := 0
		for i := range deficits {
			if deficits[i].Cmp(deficits[best]) > 0 {
				best = i
			}
		}
		want[best] = want[best].AddRaw(1)
		deficits[best].Sub(deficits[best], big.NewRat(1, 1))
		left = left.SubRaw(1)
	}
	paid := sdk.ZeroInt()
	for i, row := range rows {
		require.Equal(t, owners[i], row.Position)
		require.True(t, row.Amount.IsEqual(sdk.NewCoin(denom, want[i])))
		paid = paid.Add(row.Amount.Amount)
	}
	require.True(t, paid.Equal(assets))
	rng.Shuffle(len(owners), func(i, j int) { owners[i], owners[j] = owners[j], owners[i] })
	shuffled, err := settlement.AllocateVault(vault, coin, owners)
	require.NoError(t, err)
	require.Equal(t, rows, shuffled)
}

func TestAllocateVaultQuotas(t *testing.T) {
	rng := rand.New(rand.NewSource(21)) //nolint:gosec // Fixed seed for repeatable test inputs.
	for assets := int64(1); assets <= 7; assets++ {
		for n := int64(0); n < 64; n++ {
			checkQuotas(t, rng, sdk.NewInt(assets), sdk.NewDec(n%4+1), sdk.NewDec(n/4%4+1), sdk.NewDec(n/16+1))
		}
	}
	for range 200 {
		weights := make([]sdk.Dec, rng.Intn(32)+1)
		for i := range weights {
			weights[i] = sdk.NewDecWithPrec(rng.Int63n(1_000_000)+1, rng.Int63n(19))
		}
		checkQuotas(t, rng, sdk.NewInt(rng.Int63n(1_000_000)+1), weights...)
	}

	// Maximum SDK assets and decimal supply. Even the share atoms exceed
	// 256 bits. Adding one more atom would overflow an SDK decimal sum.
	limit := new(big.Int).Lsh(big.NewInt(1), sdkmath.MaxBitLen)
	maximum := sdkmath.NewIntFromBigInt(new(big.Int).Sub(limit, big.NewInt(1)))
	almost := sdkmath.LegacyNewDecFromBigInt(limit).Sub(sdk.OneDec())
	fraction := sdk.OneDec().Sub(sdk.SmallestDec())
	checkQuotas(t, rng, maximum, almost, fraction)
	vault, owners := vaultAndOwners(almost, fraction)
	owners[1].Shares.Amount = sdk.OneDec()
	got, err := settlement.AllocateVault(vault, sdk.NewCoin(denom, maximum), owners)
	require.Error(t, err)
	require.Nil(t, got)
}
