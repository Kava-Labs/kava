//go:build upgrade_replay && rocksdb

package app

import (
	"fmt"
	"math/big"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	params "github.com/cosmos/cosmos-sdk/x/params/types"
	"github.com/stretchr/testify/require"

	v2 "github.com/kava-labs/kava/x/bep3/migrations/v2"
	bep3 "github.com/kava-labs/kava/x/bep3/types"
	issuance "github.com/kava-labs/kava/x/issuance/types"
)

type bep3Snapshot struct {
	issuanceParams    issuance.Params
	issuer            *auth.ModuleAccount
	issued            sdk.Coins
	account, sequence uint64
	balances          sdk.Coins
	conversions       []bep3Conversion
}

func replayBEP3(t *testing.T, app *App, ctx sdk.Context, legacy bool) bep3Snapshot {
	t.Helper()
	ctx = ctx.WithGasMeter(sdk.NewInfiniteGasMeter())
	addr := auth.NewModuleAddress(bep3.ModuleName)
	acc := app.accountKeeper.GetAccount(ctx, addr).(*auth.ModuleAccount)
	require.NoError(t, acc.Validate())
	state := bep3Snapshot{
		account: acc.GetAccountNumber(), sequence: acc.GetSequence(),
		balances: app.bankKeeper.GetAllBalances(ctx, addr),
	}
	fmt.Printf("BEP3 height=%d legacy=%t balance=%q permissions=%v\n",
		ctx.BlockHeight(), legacy, state.balances, acc.Permissions)
	if legacy {
		inv, err := v2.Inspect(ctx.BlockHeight(), ctx.KVStore(app.keys[bep3.StoreKey]),
			ctx.KVStore(app.keys[params.StoreKey]), app.legacyAmino)
		require.NoError(t, err)
		fmt.Printf("BEP3 inventory height=%d active=%v completed=%d historical=%q\n",
			ctx.BlockHeight(), inv.Active, inv.Completed, inv.Current)
	} else {
		requireBEP3Retired(t, app, ctx)
	}
	// Issuance is a separate live module. Its time windows can advance
	// while ownership, authority and issued Bank supply must be preserved.
	state.issuanceParams = app.issuanceKeeper.GetParams(ctx)
	issuer := auth.NewModuleAddress(issuance.ModuleAccountName)
	state.issuer = app.accountKeeper.GetAccount(ctx, issuer).(*auth.ModuleAccount)
	require.ElementsMatch(t, []string{auth.Minter, auth.Burner}, state.issuer.Permissions)
	for _, asset := range state.issuanceParams.Assets {
		state.issued = state.issued.Add(app.bankKeeper.GetSupply(ctx, asset.Denom))
	}
	fmt.Printf("Issuance height=%d assets=%d supply=%q\n",
		ctx.BlockHeight(), len(state.issuanceParams.Assets), state.issued)

	for _, denom := range legacyBEP3Denoms {
		c := readBEP3Conversion(t, app, ctx, denom)
		fmt.Printf("BEP3 holdings height=%d denom=%s owners=%d balances=%x storage=%x\n",
			ctx.BlockHeight(), denom, c.owners, c.balances, c.storage)
		// Outstanding bank coins and actual locked ERC-20 units can
		// differ before the upgrade. Expose the signed difference and
		// require both amounts to survive independently.
		native := new(big.Int).Mul(c.bank.Amount.BigInt(), big.NewInt(10_000_000_000))
		fmt.Printf("BEP3 conversion height=%d denom=%s bank=%s contract=%s total=%s locked=%s delta=%s\n",
			ctx.BlockHeight(), denom, c.bank.Amount, c.pair.GetAddress(), c.total, c.locked, new(big.Int).Sub(c.locked, native))
		state.conversions = append(state.conversions, c)
	}
	return state
}
