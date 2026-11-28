package iavlviewer

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"

	"cosmossdk.io/log"
	dbm "github.com/cometbft/cometbft-db"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/server"
	"github.com/cosmos/cosmos-sdk/store/wrapper"
	"github.com/cosmos/iavl"
	iavldb "github.com/cosmos/iavl/db"
	ethermintserver "github.com/evmos/ethermint/server"
	"github.com/spf13/cobra"
)

const (
	DefaultCacheSize int = 10000
)

func NewCmd(opts ethermintserver.StartOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "iavlviewer <data|hash|shape|versions> <prefix> [version number]",
		Short: "Output various data, hashes, and calculations for an iavl tree",
	}

	cmd.AddCommand(newDataCmd(opts))
	cmd.AddCommand(newHashCmd(opts))
	cmd.AddCommand(newShapeCmd(opts))
	cmd.AddCommand(newVersionsCmd(opts))

	return cmd
}

// runWithTree keeps the underlying database open while the command reads lazy IAVL nodes.
func runWithTree(
	opts ethermintserver.StartOptions,
	inspect func(io.Writer, *iavl.MutableTree) error,
) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) (err error) {
		var version int64
		if len(args) > 1 {
			version, err = strconv.ParseInt(args[1], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid version number %q: %w", args[1], err)
			}
		}

		clientCtx := client.GetClientContextFromCmd(cmd)
		ctx := server.GetServerContextFromCmd(cmd)
		ctx.Config.SetRoot(clientCtx.HomeDir)
		db, err := opts.DBOpener(ctx.Viper, clientCtx.HomeDir, server.GetAppDBBackend(ctx.Viper))
		if err != nil {
			return fmt.Errorf("failed to open database at %s: %w", clientCtx.HomeDir, err)
		}
		defer func() { err = errors.Join(err, db.Close()) }()

		store := db
		if args[0] != "" {
			store = dbm.NewPrefixDB(db, []byte(args[0]))
		}
		// Inspect the committed tree without upgrading fast storage on disk.
		tree := iavl.NewMutableTree(iavldb.NewWrapper(wrapper.NewCosmosDB(store)), DefaultCacheSize, true, log.NewNopLogger())
		defer func() { err = errors.Join(err, tree.Close()) }()
		latest, err := tree.LoadVersion(version)
		if err != nil {
			return fmt.Errorf("failed to read tree with prefix %s: %w", args[0], err)
		}
		out := bufio.NewWriter(cmd.OutOrStdout())
		fmt.Fprintf(out, "Latest version: %d\nGot version: %d\n", latest, version)
		if err := inspect(out, tree); err != nil {
			return err
		}
		if err := out.Flush(); err != nil {
			return fmt.Errorf("writing viewer output: %w", err)
		}
		return nil
	}
}
