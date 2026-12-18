package v2_test

import (
	"errors"
	"testing"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	paramstypes "github.com/cosmos/cosmos-sdk/x/params/types"
	"github.com/stretchr/testify/require"

	"github.com/kava-labs/kava/app"
	v2 "github.com/kava-labs/kava/x/incentive/migrations/v2"
	"github.com/kava-labs/kava/x/incentive/types"
)

func TestMigrate(t *testing.T) {
	chain := app.NewTestApp()
	ctx := chain.NewContext(true, tmproto.Header{})
	incentiveKey := chain.GetKVStoreKey(types.StoreKey)
	paramsKey := chain.GetKVStoreKey(paramstypes.StoreKey)
	store, params := ctx.KVStore(incentiveKey), ctx.KVStore(paramsKey)
	require.NoError(t, v2.Migrate(store, params))

	// v1 has six claim families and fourteen accounting prefixes. Values
	// need not be decodable and no v1 protobufs are required at upgrade.
	for _, prefix := range []byte{
		0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09,
		0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x20,
	} {
		for _, suffix := range []byte{0, 1, 255} {
			store.Set([]byte{prefix, suffix}, []byte{0xff})
		}
	}
	for _, key := range []string{
		"ClaimEnd", "ClaimMultipliers", "USDXMintingRewardPeriods",
		"HardSupplyRewardPeriods", "HardBorrowRewardPeriods", "DelegatorRewardPeriods",
		"SwapRewardPeriods", "SavingsRewardPeriods", "EarnRewardPeriods",
	} {
		params.Set([]byte("incentive/"+key), []byte("legacy"))
	}
	other := []string{"incentive", "incentive-other/ClaimEnd", "incentives/ClaimEnd", "hard/ClaimEnd"}
	for _, key := range other {
		params.Set([]byte(key), []byte("preserved"))
	}

	// A later upgrade step can fail and discard the entire cached migration.
	cached, write := ctx.CacheContext()
	require.NoError(t, v2.Migrate(cached.KVStore(incentiveKey), cached.KVStore(paramsKey)))
	require.True(t, store.Has([]byte{0x01, 0}))
	require.True(t, params.Has([]byte("incentive/ClaimEnd")))
	write()

	for range 2 {
		assertEmpty(t, store, nil)
		assertEmpty(t, params, []byte("incentive/"))
		for _, key := range other {
			require.Equal(t, []byte("preserved"), params.Get([]byte(key)))
		}
		require.NoError(t, v2.Migrate(store, params))
	}
}

func assertEmpty(t *testing.T, store sdk.KVStore, prefix []byte) {
	t.Helper()
	it := sdk.KVStorePrefixIterator(store, prefix)
	empty := !it.Valid()
	require.NoError(t, it.Close())
	require.True(t, empty)
}

type failingStore struct {
	sdk.KVStore
	err error
}

func (s failingStore) Iterator(start, end []byte) sdk.Iterator {
	return failingIterator{s.KVStore.Iterator(start, end), s.err}
}

type failingIterator struct {
	sdk.Iterator
	err error
}

func (it failingIterator) Close() error {
	return errors.Join(it.Iterator.Close(), it.err)
}

func TestMigrateIteratorFailure(t *testing.T) {
	chain := app.NewTestApp()
	ctx := chain.NewContext(true, tmproto.Header{})
	store := ctx.KVStore(chain.GetKVStoreKey(types.StoreKey))
	params := ctx.KVStore(chain.GetKVStoreKey(paramstypes.StoreKey))
	claim, deadline := []byte{0x04, 1}, []byte("incentive/ClaimEnd")
	store.Set(claim, []byte("claim"))
	params.Set(deadline, []byte("deadline"))
	err := errors.New("close iterator")
	require.ErrorIs(t, v2.Migrate(failingStore{store, err}, params), err)
	require.ErrorIs(t, v2.Migrate(store, failingStore{params, err}), err)
	require.Equal(t, []byte("claim"), store.Get(claim))
	require.Equal(t, []byte("deadline"), params.Get(deadline))
}
