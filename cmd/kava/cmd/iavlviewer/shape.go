package iavlviewer

import (
	"fmt"
	"io"
	"strings"

	"github.com/cosmos/iavl"
	ethermintserver "github.com/evmos/ethermint/server"
	"github.com/spf13/cobra"
)

func newShapeCmd(opts ethermintserver.StartOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "shape <prefix> [version number]",
		Short: "View shape of iavl tree.",
		Args:  cobra.RangeArgs(1, 2),
		RunE:  runWithTree(opts, printShape),
	}
}

func printShape(out io.Writer, tree *iavl.MutableTree) error {
	shape, err := tree.RenderShape("  ", nodeEncoder)
	if err != nil {
		return fmt.Errorf("rendering IAVL tree: %w", err)
	}
	fmt.Fprintln(out, strings.Join(shape, "\n"))
	return nil
}
