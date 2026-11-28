package iavlviewer

import (
	"fmt"
	"io"

	"github.com/cosmos/iavl"
	ethermintserver "github.com/evmos/ethermint/server"
	"github.com/spf13/cobra"
)

func newHashCmd(opts ethermintserver.StartOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "hash <prefix> [version number]",
		Short: "Print the root hash of the iavl tree.",
		Args:  cobra.RangeArgs(1, 2),
		RunE:  runWithTree(opts, printHash),
	}
}

func printHash(out io.Writer, tree *iavl.MutableTree) error {
	fmt.Fprintf(out, "Hash: %X\n", tree.Hash())
	return nil
}
