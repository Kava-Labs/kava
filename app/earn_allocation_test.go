package app

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	vesting "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/x/earn/settlement"
	earn "github.com/kava-labs/kava/x/earn/types"
	liquid "github.com/kava-labs/kava/x/liquid/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

func (inv *earnInventory) allocateVault(denom string, positions []settlement.Position) error {
	v := inv.vaults[denom]
	assets := sdk.NewCoin(denom, inv.saved.AmountOf(denom))
	rows, err := settlement.AllocateVault(earn.NewVaultRecord(denom, v.shares), assets, positions)
	if err != nil {
		return fmt.Errorf("Earn allocation: %w", err)
	}
	if err := checkEarnAllocation(assets, v.shares, positions, rows); err != nil {
		return err
	}
	inv.allocations[denom] = rows
	return nil
}

// Positions were read in raw depositor key order. Verify the cutoff in one
// pass by comparing the smallest winning remainder with the largest losing
// remainder. On ties the last winner must precede the first loser.
func checkEarnAllocation(
	assets sdk.Coin, total sdk.Dec, positions []settlement.Position, rows []settlement.Allocation,
) error {
	denom := assets.Denom
	if len(rows) != len(positions) {
		return fmt.Errorf("Earn allocation count for %s", denom)
	}
	var smallestWin, largestLoss *big.Int
	var lastWinner, firstLoser int
	left := assets.Amount
	for i, row := range rows {
		p := positions[i]
		if !row.Owner.Equals(p.Owner) || row.Shares.Denom != denom || !row.Shares.Amount.Equal(p.Shares.Amount) ||
			row.Amount.Denom != denom {
			return fmt.Errorf("Earn allocation mismatch for %s at row %d", denom, i)
		}
		numerator := new(big.Int).Mul(assets.Amount.BigInt(), p.Shares.Amount.BigInt())
		floor, rem := numerator.QuoRem(numerator, total.BigInt(), new(big.Int))
		extra := new(big.Int).Sub(row.Amount.Amount.BigInt(), floor)
		switch {
		case extra.Sign() == 0:
			if largestLoss == nil || rem.Cmp(largestLoss) > 0 {
				largestLoss, firstLoser = rem, i
			}
		case extra.Cmp(big.NewInt(1)) == 0 && rem.Sign() > 0:
			if smallestWin == nil || rem.Cmp(smallestWin) <= 0 {
				smallestWin, lastWinner = rem, i
			}
		default:
			return fmt.Errorf("invalid Earn return for %s at row %d", denom, i)
		}
		if row.Amount.Amount.GT(left) {
			return fmt.Errorf("excess Earn returns for %s", denom)
		}
		left = left.Sub(row.Amount.Amount)
	}
	if smallestWin != nil && largestLoss != nil {
		cmp := smallestWin.Cmp(largestLoss)
		if cmp < 0 || (cmp == 0 && lastWinner > firstLoser) {
			return fmt.Errorf("incorrect Earn remainder order for %s", denom)
		}
	}
	if !left.IsZero() {
		return fmt.Errorf("unallocated Earn assets for %s: %s", denom, left)
	}
	return nil
}

func TestEarnAllocationCutoff(t *testing.T) {
	// Both assignments conserve the single unit and stay within quota.
	// Check the ranking independently of the allocator.
	for _, tc := range []struct {
		name string
		a, b int64
	}{
		{"smaller remainder", 2, 1},
		{"later raw address", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := ukava(1)
			total := sdk.NewDec(tc.a + tc.b)
			positions := []settlement.Position{
				{Owner: bytes.Repeat([]byte{1}, 20), Shares: earn.NewVaultShare("ukava", sdk.NewDec(tc.a))},
				{Owner: bytes.Repeat([]byte{2}, 20), Shares: earn.NewVaultShare("ukava", sdk.NewDec(tc.b))},
			}
			rows := []settlement.Allocation{
				{Position: positions[0], Amount: ukava(1)},
				{Position: positions[1], Amount: ukava(0)},
			}
			require.NoError(t, checkEarnAllocation(assets, total, positions, rows))
			rows[0].Amount, rows[1].Amount = rows[1].Amount, rows[0].Amount
			require.ErrorContains(t, checkEarnAllocation(assets, total, positions, rows), "remainder order")
		})
	}
}

type earnQuotes struct {
	positions, withWallet, belowFloor, belowAllocation int
	digest                                             []byte
}

// Apply the post-repair exchange rate to the opening spendable balance
// plus the Earn allocation. Reading the credited wallet would add it twice.
// A positive quote does not establish burn eligibility or unbonding credit.
func quoteEarnBKAVA(t *testing.T, app *App, opening, rates sdk.Context, inv earnInventory) earnQuotes {
	t.Helper()
	opening, _ = opening.WithBlockTime(rates.BlockTime()).CacheContext()
	rates, _ = rates.CacheContext()
	var quotes earnQuotes
	digest := sha256.New()
	for _, denom := range slices.Sorted(maps.Keys(inv.allocations)) {
		if !isBKAVADenom(denom) {
			continue
		}
		addr, err := liquid.ParseLiquidStakingTokenDenom(denom)
		require.NoError(t, err)
		require.Equal(t, denom, app.liquidKeeper.GetLiquidStakingTokenDenom(addr))
		val, ok := app.stakingKeeper.GetValidator(rates, addr)
		require.True(t, ok, denom)
		require.True(t, val.DelegatorShares.IsPositive(), denom)
		assets := inv.saved.AmountOf(denom)
		for _, row := range inv.allocations[denom] {
			wallet := app.bankKeeper.SpendableCoin(opening, row.Owner, denom).Amount
			floor := floorVaultAssets(assets, row.Shares.Amount, inv.vaults[denom].shares)
			before := val.TokensFromShares(sdk.NewDecFromInt(wallet.Add(floor))).TruncateInt()
			after := val.TokensFromShares(sdk.NewDecFromInt(wallet.Add(row.Amount.Amount))).TruncateInt()
			fmt.Fprintf(digest, "%s %x %s %s %s\n", denom, row.Owner.Bytes(), wallet, before, after)
			quotes.positions++
			if wallet.IsPositive() {
				quotes.withWallet++
			}
			if before.IsZero() {
				quotes.belowFloor++
			}
			if after.IsZero() {
				quotes.belowAllocation++
			}
		}
	}
	quotes.digest = digest.Sum(nil)
	return quotes
}

func TestEarnAllocationQuotes(t *testing.T) {
	g := internalTestnetGenesis(t)
	withApp := newProtocolAppRunner(t, g.ChainID, MakeEncodingConfig())
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, g)
		ctx, _ := nextProtocolBlock(t, app, &header, votes).CacheContext()
		val, ok := app.stakingKeeper.GetValidatorByConsAddr(ctx, votes[0].Validator.Address)
		require.True(t, ok)
		other, ok := app.stakingKeeper.GetValidatorByConsAddr(ctx, votes[1].Validator.Address)
		require.True(t, ok)
		denom := app.liquidKeeper.GetLiquidStakingTokenDenom(val.GetOperator())
		different := app.liquidKeeper.GetLiquidStakingTokenDenom(other.GetOperator())
		val.Tokens, val.DelegatorShares = sdk.NewInt(10), sdk.NewDec(20)
		app.stakingKeeper.SetValidator(ctx, val)

		// Three equal shares of four units. The first holder gets two,
		// the second already has one and the third has one locked.
		funds := TestApp{App: *app}
		saved := sdk.NewCoins(sdk.NewInt64Coin(denom, 4))
		require.NoError(t, funds.FundModuleAccount(ctx, savings.ModuleName, saved))
		addr := app.accountKeeper.GetModuleAccount(ctx, earn.ModuleName).GetAddress()
		app.savingsKeeper.SetDeposit(ctx, savings.NewDeposit(addr, saved))
		app.earnKeeper.SetVaultRecord(ctx, earn.NewVaultRecord(denom, sdk.NewDec(3)))
		for i := byte(1); i <= 3; i++ {
			owner := sdk.AccAddress(bytes.Repeat([]byte{i}, 20))
			shares := earn.NewVaultShares(earn.NewVaultShare(denom, sdk.OneDec()))
			app.earnKeeper.SetVaultShareRecord(ctx, earn.NewVaultShareRecord(owner, shares))
			one := sdk.NewCoins(sdk.NewInt64Coin(denom, 1))
			switch i {
			case 1:
				app.accountKeeper.SetAccount(ctx, app.accountKeeper.NewAccountWithAddress(ctx, owner))
			case 2:
				require.NoError(t, funds.FundAccount(ctx, owner, one))
			case 3:
				now := ctx.BlockTime().Unix()
				acc := vesting.NewContinuousVestingAccount(auth.NewBaseAccountWithAddress(owner), one, now, now+10)
				app.accountKeeper.SetAccount(ctx, app.accountKeeper.NewAccount(ctx, acc))
				require.NoError(t, funds.FundAccount(ctx, owner, one.Add(sdk.NewInt64Coin(different, 5))))
			}
		}

		inv := mustReadEarnCustody(t, app, ctx)
		after, _ := ctx.CacheContext()
		require.NoError(t, savingsSettlement(app).Settle(after, nil))
		for i, amount := range []int64{2, 2, 1} {
			owner := sdk.AccAddress(bytes.Repeat([]byte{byte(i + 1)}, 20))
			require.Equal(t, sdk.NewInt64Coin(denom, amount), app.bankKeeper.SpendableCoin(after, owner, denom))
		}
		quotes := quoteEarnBKAVA(t, app, ctx, after, inv)
		require.Equal(t, 3, quotes.positions)
		require.Equal(t, 1, quotes.withWallet)
		require.Equal(t, 2, quotes.belowFloor)
		require.Equal(t, 1, quotes.belowAllocation)

		// Liquid uses TokensFromShares before truncating to whole tokens.
		// Truncating the intermediate decimal instead would reject one unit.
		val.DelegatorShares = sdk.NewDec(10).Add(sdk.SmallestDec())
		app.stakingKeeper.SetValidator(after, val)
		require.True(t, val.TokensFromSharesTruncated(sdk.OneDec()).TruncateInt().IsZero())
		quotes = quoteEarnBKAVA(t, app, ctx, after, inv)
		require.Equal(t, 1, quotes.withWallet)
		require.Zero(t, quotes.belowFloor)
		require.Zero(t, quotes.belowAllocation)
		// The original coin is spendable if vesting ends at the upgrade.
		unlocked := after.WithBlockTime(ctx.BlockTime().Add(10 * time.Second))
		require.Equal(t, 2, quoteEarnBKAVA(t, app, ctx, unlocked, inv).withWallet)
		require.Equal(t, inv, mustReadEarnCustody(t, app, ctx))
	})
}
