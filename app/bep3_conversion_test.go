package app

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/big"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	bep3types "github.com/kava-labs/kava/x/bep3/types"
	evmutiltypes "github.com/kava-labs/kava/x/evmutil/types"
)

// These conversion pairs must keep working independently of the set of
// assets configured for atomic swaps.
var legacyBEP3Denoms = []string{"bnb", "btcb", "busd", "xrpb"}

type bep3Conversion struct {
	pair              evmutiltypes.ConversionPair
	bank              sdk.Coin
	total, locked     *big.Int
	owners            int
	balances, storage []byte
}

func readBEP3Conversion(t *testing.T, app *App, ctx sdk.Context, denom string) bep3Conversion {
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
	// A transfer between two holders would leave both supply and escrow
	// unchanged. Include the native balances and the contract's own storage.
	bank := app.bankKeeper.GetSupply(ctx, denom)
	owners, balances := bep3Balances(t, app, ctx, bank)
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
	return bep3Conversion{
		pair: pair, bank: bank, total: total, locked: locked,
		owners: owners, balances: balances, storage: storage.Sum(nil),
	}
}

// Use the denom index in key order, and reconcile it against Bank supply.
func bep3Balances(t *testing.T, app *App, ctx sdk.Context, supply sdk.Coin) (int, []byte) {
	t.Helper()
	h := sha256.New()
	total := sdk.ZeroInt()
	var count int
	page := &query.PageRequest{Limit: 500}
	for {
		resp, err := app.bankKeeper.DenomOwners(sdk.WrapSDKContext(ctx), &banktypes.QueryDenomOwnersRequest{
			Denom: supply.Denom, Pagination: page,
		})
		require.NoError(t, err)
		for _, owner := range resp.DenomOwners {
			fmt.Fprintf(h, "%s:%s\n", owner.Address, owner.Balance)
			total = total.Add(owner.Balance.Amount)
			count++
		}
		page.Key = resp.Pagination.NextKey
		if len(page.Key) == 0 {
			break
		}
	}
	require.Equal(t, supply.Amount, total, supply.Denom)
	return count, h.Sum(nil)
}

func TestBEP3ConversionsWithoutSwapAssets(t *testing.T) {
	genesis := internalTestnetGenesis(t)
	config := MakeEncodingConfig()
	var state GenesisState
	require.NoError(t, json.Unmarshal(genesis.AppState, &state))
	state[bep3types.ModuleName] = ModuleBasics.DefaultGenesis(config.Marshaler)[bep3types.ModuleName]
	var err error
	genesis.AppState, err = json.Marshal(state)
	require.NoError(t, err)
	withApp := newProtocolAppRunner(t, genesis.ChainID, config)
	withApp(func(app *App) {
		header, votes := initInternalTestnet(t, app, genesis)
		parent := nextProtocolBlock(t, app, &header, votes)
		require.Empty(t, app.bep3Keeper.GetParams(parent).AssetParams)
		require.Empty(t, app.bep3Keeper.GetAllAssetSupplies(parent))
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
