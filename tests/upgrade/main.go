// Command upgrade runs a local mainnet checkpoint rehearsal from the Kava
// checkout. The Makefile targets are deliberately separate from CI.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/kava-labs/kava/tests/upgrade/internal/checkpoint"
)

const (
	privateDir  = 0o700
	privateFile = 0o600
)

const usage = `from the Kava checkout, run one of:
  make upgrade-verify     Verify checkpoint and input files without Docker
  make test-upgrade       Replay one control block and two complete upgrades

UPGRADE_CACHE defaults to the user cache directory under kava/upgrade.
UPGRADE_HEIGHT selects a retained checkpoint (default: current).
UPGRADE_REF selects a trusted local Git revision including these tests
(default: working tree, including non-ignored untracked Go files).
UPGRADE_OFFLINE=1 requires matching local images. Initial builds may
download dependencies. Replay containers always run without networking`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) != 1 || (args[0] != "test-upgrade" && args[0] != "upgrade-verify") {
		return errors.New(usage)
	}
	root, err := cacheRoot()
	if err != nil {
		return err
	}
	var height int64
	if v := os.Getenv("UPGRADE_HEIGHT"); v != "" {
		height, err = strconv.ParseInt(v, 10, 64)
		if err != nil || height <= 0 {
			return fmt.Errorf("expected a positive UPGRADE_HEIGHT, got %q", v)
		}
	}
	// A mistaken path (even the frozen home itself) must never create files.
	if info, err := os.Lstat(filepath.Join(root, "current.json")); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("no checkpoint pointer in %s", root)
	}
	lock, err := lockCache(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	entry, err := checkpoint.Load(root, height)
	if err != nil {
		return fmt.Errorf("load checkpoint: %w", err)
	}
	if err := entry.VerifyInputs(); err != nil {
		return fmt.Errorf("verify replay inputs: %w", err)
	}
	if err := entry.Verify(); err != nil {
		return fmt.Errorf("verify checkpoint: %w", err)
	}
	fmt.Printf("verified %s height %d (%d files, %d bytes)\n", entry.Chain, entry.Height, len(entry.Files), entry.Bytes)
	if args[0] == "upgrade-verify" {
		return nil
	}
	return rehearse(ctx, root, entry)
}

func cacheRoot() (string, error) {
	dir := os.Getenv("UPGRADE_CACHE")
	if dir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("find user cache: %w", err)
		}
		dir = filepath.Join(cache, "kava", "upgrade")
	}
	path, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve cache: %w", err)
	}
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("open local checkpoint cache %s: %w", path, err)
	}
	checkout, err := filepath.Abs(".")
	if err == nil {
		checkout, err = filepath.EvalSymlinks(checkout)
	}
	if err != nil {
		return "", fmt.Errorf("resolve checkout: %w", err)
	}
	rel, err := filepath.Rel(checkout, root)
	if err != nil || filepath.IsLocal(rel) || strings.ContainsAny(root, ",\n") {
		return "", errors.New("use a cache outside the checkout, without commas or newlines in its path")
	}
	return root, nil
}

func lockCache(root string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(root, ".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, privateFile)
	if err != nil {
		return nil, fmt.Errorf("open cache lock: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		defer lock.Close()
		return nil, fmt.Errorf("lock cache %s: %w", root, err)
	}
	return lock, nil
}
