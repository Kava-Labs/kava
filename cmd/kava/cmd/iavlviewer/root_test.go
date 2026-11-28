package iavlviewer

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"testing"

	"cosmossdk.io/log"
	dbm "github.com/cometbft/cometbft-db"
	servertypes "github.com/cosmos/cosmos-sdk/server/types"
	"github.com/cosmos/cosmos-sdk/store/wrapper"
	"github.com/cosmos/iavl"
	iavldb "github.com/cosmos/iavl/db"
	ethermintserver "github.com/evmos/ethermint/server"
	"github.com/stretchr/testify/require"
)

func TestInspectPersistedVersions(t *testing.T) {
	dir := t.TempDir()
	const prefix = "s/k:bank/"
	open := func(servertypes.AppOptions, string, dbm.BackendType) (dbm.DB, error) {
		return dbm.NewDB("application", dbm.GoLevelDBBackend, dir)
	}
	db, err := open(nil, dir, dbm.GoLevelDBBackend)
	require.NoError(t, err)
	store := wrapper.NewCosmosDB(dbm.NewPrefixDB(db, []byte(prefix)))
	tree := iavl.NewMutableTree(iavldb.NewWrapper(store), DefaultCacheSize, true, log.NewNopLogger())
	set := func(key, value string) {
		t.Helper()
		_, err := tree.Set([]byte(key), []byte(value))
		require.NoError(t, err)
	}
	set("alpha", "first")
	set("beta", "second")
	firstHash, _, err := tree.SaveVersion()
	require.NoError(t, err)
	set("alpha", "updated")
	set("gamma", "third")
	latestHash, _, err := tree.SaveVersion()
	require.NoError(t, err)
	require.NoError(t, tree.Close())
	require.NoError(t, db.Close())

	inspect := func(args ...string) (string, error) {
		cmd := NewCmd(ethermintserver.StartOptions{DBOpener: open})
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	data, err := inspect("data", prefix, "1")
	require.NoError(t, err)
	require.Contains(t, data, fmt.Sprintf("  alpha\n    %X", sha256.Sum256([]byte("first"))))
	require.Contains(t, data, "  beta\n")
	require.NotContains(t, data, "gamma")
	data, err = inspect("data", prefix)
	require.NoError(t, err)
	require.Contains(t, data, fmt.Sprintf("  alpha\n    %X", sha256.Sum256([]byte("updated"))))
	require.Contains(t, data, "  gamma\n")
	for _, version := range []struct {
		args []string
		hash []byte
	}{{[]string{"hash", prefix, "1"}, firstHash}, {[]string{"hash", prefix}, latestHash}} {
		output, err := inspect(version.args...)
		require.NoError(t, err)
		require.Contains(t, output, fmt.Sprintf("Hash: %X\n", version.hash))
	}
	shape, err := inspect("shape", prefix)
	require.NoError(t, err)
	for _, key := range []string{"alpha", "beta", "gamma"} {
		require.Contains(t, shape, key)
	}
	versions, err := inspect("versions", prefix)
	require.NoError(t, err)
	require.Contains(t, versions, "Available versions:\n  1\n  2\n")
	_, err = inspect("data", prefix, "15")
	require.Error(t, err)

	// A viewer must leave a store created without fast nodes eligible for upgrade.
	db, err = open(nil, dir, dbm.GoLevelDBBackend)
	require.NoError(t, err)
	store = wrapper.NewCosmosDB(dbm.NewPrefixDB(db, []byte(prefix)))
	tree = iavl.NewMutableTree(iavldb.NewWrapper(store), DefaultCacheSize, false, log.NewNopLogger())
	upgradeable, err := tree.IsUpgradeable()
	require.NoError(t, err)
	require.True(t, upgradeable)
	require.NoError(t, tree.Close())
	require.NoError(t, db.Close())
}
