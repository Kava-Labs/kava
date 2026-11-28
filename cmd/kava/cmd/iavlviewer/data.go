package iavlviewer

import (
	"crypto/sha256"
	"fmt"
	"io"

	"github.com/cosmos/iavl"
	ethermintserver "github.com/evmos/ethermint/server"
	"github.com/spf13/cobra"
)

func newDataCmd(opts ethermintserver.StartOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "data <prefix> [version number]",
		Short: "View all keys, hash, & size of tree.",
		Args:  cobra.RangeArgs(1, 2),
		RunE:  runWithTree(opts, printData),
	}
}

func printData(out io.Writer, tree *iavl.MutableTree) error {
	fmt.Fprintln(out, "Printing all keys with hashed values (to detect diff)")
	_, err := tree.Iterate(func(key, value []byte) bool {
		fmt.Fprintf(out, "  %s\n    %X\n", parseWeaveKey(key), sha256.Sum256(value))
		return false
	})
	if err != nil {
		return fmt.Errorf("iterating IAVL entries: %w", err)
	}
	fmt.Fprintf(out, "Hash: %X\nSize: %X\n", tree.Hash(), tree.Size())
	return nil
}
