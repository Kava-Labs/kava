// Package v2 retires the v1 incentive store and parameter subspace.
package v2

import (
	"bytes"
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/x/incentive/types"
)

// Migrate closes all claims without synchronizing or paying rewards. The
// incentive store is dedicated to rewards, but x/params is shared by modules.
func Migrate(incentive, params sdk.KVStore) error {
	rewardKeys, err := collectKeys(incentive, nil)
	if err != nil {
		return fmt.Errorf("read incentive store: %w", err)
	}
	paramKeys, err := collectKeys(params, []byte(types.ModuleName+"/"))
	if err != nil {
		return fmt.Errorf("read incentive parameters: %w", err)
	}

	for _, key := range rewardKeys {
		incentive.Delete(key)
	}
	for _, key := range paramKeys {
		params.Delete(key)
	}
	return nil
}

// Copy only keys, in store order. Close both iterators before any writes.
func collectKeys(store sdk.KVStore, prefix []byte) ([][]byte, error) {
	it := sdk.KVStorePrefixIterator(store, prefix)
	var keys [][]byte
	for ; it.Valid(); it.Next() {
		keys = append(keys, bytes.Clone(it.Key()))
	}
	if err := it.Close(); err != nil {
		return nil, fmt.Errorf("close iterator: %w", err)
	}
	return keys, nil
}
