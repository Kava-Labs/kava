package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kava-labs/kava/tests/upgrade/internal/checkpoint"
)

func offlineMode() (bool, error) {
	v := os.Getenv("UPGRADE_OFFLINE")
	if v == "" {
		return false, nil
	}
	offline, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("expected UPGRADE_OFFLINE=1 or 0: %w", err)
	}
	return offline, nil
}

func rehearse(ctx context.Context, root string, entry *checkpoint.Entry) (err error) {
	offline, err := offlineMode()
	if err != nil {
		return err
	}
	dir := filepath.Join(root, "evidence")
	if err := os.Mkdir(dir, privateDir); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create evidence directory: %w", err)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("expected a real evidence directory at %s", dir)
	}
	f, err := os.CreateTemp(dir, fmt.Sprintf("%d-*.log", entry.Height))
	if err != nil {
		return fmt.Errorf("open replay log: %w", err)
	}
	fmt.Println("evidence", f.Name())
	log := io.MultiWriter(os.Stdout, f)
	start := time.Now()
	defer func() {
		if err != nil {
			fmt.Fprintln(log, "FAILED", err)
		} else {
			fmt.Fprintf(log, "PASS source reverified, elapsed %s\n", time.Since(start).Round(time.Millisecond))
		}
		err = errors.Join(err, f.Close())
	}()
	ref := os.Getenv("UPGRADE_REF")
	fmt.Fprintf(log, "%s height %d app %s worktree=%t\n", entry.Chain, entry.Height, entry.AppHash, ref == "")
	fmt.Fprintln(log, "checkpoint sha256", entry.ManifestSHA256)
	fmt.Fprintln(log, "inputs sha256", entry.InputsSHA256)
	pair, err := buildApps(ctx, log, ref, offline)
	if err != nil {
		return err
	}
	// Recheck both the frozen source and the replay inputs even on failure.
	defer func() {
		err = errors.Join(err, entry.Verify(), entry.VerifyInputs())
	}()
	if _, err := pair.run(ctx, log, root, entry, true); err != nil {
		return err
	}
	first, err := pair.run(ctx, log, root, entry, false)
	if err != nil {
		return err
	}
	second, err := pair.run(ctx, log, root, entry, false)
	if err != nil {
		return err
	}
	if !slices.Equal(first, second) {
		return fmt.Errorf("non-deterministic upgrade commits: %v vs %v", first, second)
	}
	fmt.Fprintln(log, "identical commits from U-1 through U+2")
	return nil
}

func (pair apps) run(
	ctx context.Context, log io.Writer, root string, entry *checkpoint.Entry, control bool,
) (commits []string, err error) {
	dir, err := os.MkdirTemp(root, "work-*")
	if err != nil {
		return nil, fmt.Errorf("create replay workspace: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	home := filepath.Join(dir, "home")
	start := time.Now()
	if err := entry.CopyHome(home); err != nil {
		return nil, fmt.Errorf("restore checkpoint: %w", err)
	}
	fmt.Fprintf(log, "restored and verified %d bytes in %s\n", entry.Bytes, time.Since(start).Round(time.Millisecond))
	phases := []string{"schedule", "resume", "restart"}
	expected := 4
	if control {
		phases, expected = []string{"control"}, 1
	}
	var transcript strings.Builder
	for i, phase := range phases {
		img := pair.candidate
		if i == 0 {
			img = pair.old
		}
		text, err := img.probe(ctx, log, phase, entry.Inputs, home)
		if err != nil {
			return nil, err
		}
		transcript.WriteString(text)
	}
	return commitHashes(transcript.String(), entry.Height, expected)
}

var commitLine = regexp.MustCompile(`(?m)^commit ([0-9]+) ([0-9A-F]{64})$`)

func commitHashes(output string, height int64, expected int) ([]string, error) {
	lines := commitLine.FindAllStringSubmatch(output, -1)
	if strings.Count("\n"+output, "\ncommit ") != len(lines) {
		return nil, errors.New("malformed commit line")
	}
	if len(lines) != expected {
		return nil, fmt.Errorf("got %d commits, expected %d", len(lines), expected)
	}
	hashes := make([]string, len(lines))
	for i, line := range lines {
		want := height + int64(i) + 1
		if line[1] != strconv.FormatInt(want, 10) {
			return nil, fmt.Errorf("expected commit at %d, got %s", want, line[1])
		}
		hashes[i] = line[2]
	}
	return hashes, nil
}
