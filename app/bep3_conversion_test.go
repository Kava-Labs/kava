package app

import (
	"crypto/sha256"
	"fmt"
	"math/big"
	"testing"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	evmutiltypes "github.com/kava-labs/kava/x/evmutil/types"
)

// These conversion pairs must keep working independently of the set of
// assets configured for atomic swaps.
var legacyBEP3Denoms = []string{"bnb", "btcb", "busd", "xrpb"}

type bep3Conversion struct {
	bep3Backing
	owners   int
	balances []byte
}

type bep3Backing struct {
	pair          evmutiltypes.ConversionPair
	bank          sdk.Coin
	total, locked *big.Int
	storage       []byte
}

func readBEP3Conversion(t *testing.T, app *App, ctx sdk.Context, denom string) bep3Conversion {
	t.Helper()
	c := bep3Conversion{bep3Backing: readBEP3Backing(t, app, ctx, denom)}
	h := sha256.New()
	visitBEP3Balances(t, app, ctx, c.bank, func(address string, balance sdk.Coin) {
		fmt.Fprintf(h, "%s:%s\n", address, balance)
		c.owners++
	})
	c.balances = h.Sum(nil)
	return c
}

func readBEP3Backing(t *testing.T, app *App, ctx sdk.Context, denom string) bep3Backing {
	t.Helper()
	// Even balanceOf and totalSupply use ApplyMessage. Never commit the
	// EVM calls or charge their gas to the block being checked.
	ctx, _ = ctx.CacheContext()
	ctx = ctx.WithGasMeter(sdk.NewInfiniteGasMeter())
	// Before the first BeginBlock after reopening the database the live
	// keeper has no chain ID. Initialize a private copy for these calls.
	evm := *app.evmKeeper
	evm.WithChainID(ctx)
	k := app.evmutilKeeper
	k.SetEvmKeeper(&evm)
	pair, err := k.GetEnabledConversionPairFromDenom(ctx, denom)
	require.NoError(t, err, denom)
	contract := pair.GetAddress()
	reverse, err := k.GetEnabledConversionPairFromERC20Address(ctx, contract)
	require.NoError(t, err)
	require.Equal(t, pair, reverse)
	bank := app.bankKeeper.GetSupply(ctx, denom)
	storage := sha256.New()
	evm.ForEachStorage(ctx, contract.Address, func(key, value common.Hash) bool {
		storage.Write(key[:])
		storage.Write(value[:])
		return true
	})

	total, err := k.QueryERC20TotalSupply(ctx, contract)
	require.NoError(t, err, denom)
	locked, err := k.QueryERC20BalanceOf(ctx, contract, evmutiltypes.NewInternalEVMAddress(evmutiltypes.ModuleEVMAddress))
	require.NoError(t, err, denom)
	return bep3Backing{pair: pair, bank: bank, total: total, locked: locked, storage: storage.Sum(nil)}
}

// Use the denom index in key order, and reconcile it against Bank supply.
func visitBEP3Balances(t *testing.T, app *App, ctx sdk.Context, supply sdk.Coin, visit func(string, sdk.Coin)) {
	t.Helper()
	ctx = ctx.WithGasMeter(sdk.NewInfiniteGasMeter())
	total := sdk.ZeroInt()
	page := &query.PageRequest{Limit: 500}
	for {
		resp, err := app.bankKeeper.DenomOwners(sdk.WrapSDKContext(ctx), &banktypes.QueryDenomOwnersRequest{
			Denom: supply.Denom, Pagination: page,
		})
		require.NoError(t, err)
		for _, owner := range resp.DenomOwners {
			visit(owner.Address, owner.Balance)
			total = total.Add(owner.Balance.Amount)
		}
		page.Key = resp.Pagination.NextKey
		if len(page.Key) == 0 {
			break
		}
	}
	require.Equal(t, supply.Amount, total, supply.Denom)
}

// Check conversion backing, contract storage and every native holder.
// Savings can keep part of a denomination after returning direct deposits.
func checkConversionReturns(
	t *testing.T, app *App, before, after sdk.Context, sender sdk.AccAddress,
	returns map[string]sdk.Coins, denoms []string,
) {
	t.Helper()
	for _, denom := range denoms {
		backing := readBEP3Backing(t, app, before, denom)
		require.Equal(t, backing, readBEP3Backing(t, app, after, denom), denom)
		want := make(map[string]sdkmath.Int)
		visitBEP3Balances(t, app, before, backing.bank, func(address string, balance sdk.Coin) {
			_, seen := want[address]
			require.False(t, seen, "duplicate %s holder %s", denom, address)
			want[address] = balance.Amount
		})
		source := sender.String()
		for address, coins := range returns {
			if change := coins.AmountOf(denom); change.IsPositive() {
				balance, ok := want[source]
				require.True(t, ok && balance.GTE(change), "insufficient %s at %s", denom, source)
				want[source] = balance.Sub(change)
				if current, found := want[address]; found {
					change = change.Add(current)
				}
				want[address] = change
			}
		}
		if left, ok := want[source]; ok && left.IsZero() {
			delete(want, source)
		}
		visitBEP3Balances(t, app, after, backing.bank, func(address string, balance sdk.Coin) {
			require.Equal(t, want[address], balance.Amount, "%s at %s", denom, address)
			delete(want, address)
		})
		require.Empty(t, want, denom)
	}
}

func TestBEP3ConversionsWithoutSwapAssets(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		parent := nextProtocolBlock(t, app, &header, votes)
		requireBEP3Retired(t, app, parent)
		owner := sdk.AccAddress("conversion recipient")
		evmOwner := evmutiltypes.BytesToInternalEVMAddress(owner)
		k := app.evmutilKeeper
		for _, denom := range legacyBEP3Denoms {
			t.Run(denom, func(t *testing.T) {
				ctx, _ := parent.CacheContext()
				app.accountKeeper.SetAccount(ctx, app.accountKeeper.NewAccountWithAddress(ctx, owner))
				contract, err := k.DeployTestMintableERC20Contract(ctx, denom, denom, 18)
				require.NoError(t, err)
				params := k.GetParams(ctx)
				params.EnabledConversionPairs = evmutiltypes.NewConversionPairs(evmutiltypes.NewConversionPair(contract, denom))
				k.SetParams(ctx, params)

				// Start with a nonzero reserve, so the round trip must also
				// restore the exact storage slots (including the module's).
				module := evmutiltypes.NewInternalEVMAddress(evmutiltypes.ModuleEVMAddress)
				reserve := big.NewInt(10_000_000_000)
				require.NoError(t, k.MintERC20(ctx, contract, module, reserve))
				// Two whole native units and seven ERC-20 units of change.
				amount := big.NewInt(20_000_000_007)
				require.NoError(t, k.MintERC20(ctx, contract, evmOwner, amount))
				nonce := app.evmKeeper.GetNonce(ctx, evmutiltypes.ModuleEVMAddress)
				gas := ctx.GasMeter().GasConsumed()
				before := readBEP3Conversion(t, app, ctx, denom)
				require.Equal(t, gas, ctx.GasMeter().GasConsumed())
				require.Equal(t, nonce, app.evmKeeper.GetNonce(ctx, evmutiltypes.ModuleEVMAddress))
				require.Equal(t, new(big.Int).Add(reserve, amount), before.total)
				require.Equal(t, reserve, before.locked)
				require.ErrorIs(t, k.ConvertERC20ToCoin(ctx, evmOwner, owner, contract, sdk.NewInt(9_999_999_999)),
					evmutiltypes.ErrInsufficientConversionAmount)
				require.Equal(t, before, readBEP3Conversion(t, app, ctx, denom))

				require.NoError(t, k.ConvertERC20ToCoin(ctx, evmOwner, owner, contract, sdk.NewIntFromBigInt(amount)))
				coin := sdk.NewInt64Coin(denom, 2)
				require.Equal(t, coin, app.bankKeeper.GetBalance(ctx, owner, denom))
				after := readBEP3Conversion(t, app, ctx, denom)
				require.Equal(t, before.bank.Add(coin), after.bank)
				require.Equal(t, before.total, after.total)
				require.Equal(t, big.NewInt(30_000_000_000), after.locked)
				left, err := k.QueryERC20BalanceOf(ctx, contract, evmOwner)
				require.NoError(t, err)
				require.Equal(t, big.NewInt(7), left)

				recipient := sdk.AccAddress("other coin recipient")
				movedCoin, _ := ctx.CacheContext()
				require.NoError(t, app.bankKeeper.SendCoins(movedCoin, owner, recipient, sdk.NewCoins(coin)))
				mapped := readBEP3Conversion(t, app, movedCoin, denom)
				require.Equal(t, after.bank, mapped.bank)
				require.NotEqual(t, after.balances, mapped.balances)

				require.NoError(t, k.ConvertCoinToERC20(ctx, owner, evmOwner, coin))
				require.True(t, app.bankKeeper.GetBalance(ctx, owner, denom).IsZero())
				require.Equal(t, before, readBEP3Conversion(t, app, ctx, denom))
				restored, err := k.QueryERC20BalanceOf(ctx, contract, evmOwner)
				require.NoError(t, err)
				require.Equal(t, amount, restored)

				// A holder-only transfer changes storage even though totalSupply
				// and the module balance still match.
				_, err = k.CallEVM(ctx, evmutiltypes.ERC20MintableBurnableContract.ABI,
					evmOwner.Address, contract, "transfer", common.HexToAddress("0x1234"), big.NewInt(1))
				require.NoError(t, err)
				moved := readBEP3Conversion(t, app, ctx, denom)
				require.Equal(t, before.total, moved.total)
				require.Equal(t, before.locked, moved.locked)
				require.NotEqual(t, before.storage, moved.storage)
			})
		}
	})
}
