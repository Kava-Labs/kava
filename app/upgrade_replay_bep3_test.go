//go:build upgrade_replay && rocksdb

package app

import (
	"fmt"
	"math/big"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	bep3types "github.com/kava-labs/kava/x/bep3/types"
)

type bep3Snapshot struct {
	params      bep3types.Params
	current     sdk.Coins
	conversions []bep3Conversion
}

func replayBEP3(t *testing.T, app *App, ctx sdk.Context) bep3Snapshot {
	t.Helper()
	inv, err := readBEP3Inventory(app, ctx.WithGasMeter(sdk.NewInfiniteGasMeter()))
	require.NoError(t, err)
	fmt.Printf("BEP3 height=%d incoming=%q outgoing=%q escrow=%q completed_in=%q completed_out=%q\n",
		ctx.BlockHeight(), inv.incoming.pending(), inv.outgoing.pending(), inv.escrow,
		inv.incoming.completed, inv.outgoing.completed)
	require.NoError(t, inv.ready())
	state := bep3Snapshot{params: inv.params}
	// The live begin blocker advances or resets the rate limit window.
	// Compare historical issuance separately from Bank and EVM custody.
	for _, supply := range inv.supplies {
		fmt.Printf("BEP3 supply height=%d current=%s limited=%s elapsed=%s\n",
			ctx.BlockHeight(), supply.CurrentSupply, supply.TimeLimitedCurrentSupply, supply.TimeElapsed)
		state.current = state.current.Add(supply.CurrentSupply)
	}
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
