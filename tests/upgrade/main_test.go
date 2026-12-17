package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kava-labs/kava/tests/upgrade/internal/checkpoint"
)

func TestCacheLock(t *testing.T) {
	dir := t.TempDir()
	lock, err := lockCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockCache(dir); err == nil {
		t.Fatal("allowed concurrent access to a cache")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := lockCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
}

func TestBadCacheSelection(t *testing.T) {
	root := t.TempDir()
	t.Setenv("UPGRADE_CACHE", root)
	for _, args := range [][]string{{"upgrade-verify"}, {"test-upgrade"}, {"unknown"}, {}} {
		if err := run(t.Context(), args); err == nil {
			t.Fatalf("accepted %v without a checkpoint", args)
		}
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 0 {
		t.Fatalf("modified an unrecognized directory: %v, %v", files, err)
	}
	for _, v := range []string{"-1", "0", "latest"} {
		t.Setenv("UPGRADE_HEIGHT", v)
		err := run(t.Context(), []string{"test-upgrade"})
		if err == nil || !strings.Contains(err.Error(), "UPGRADE_HEIGHT") {
			t.Errorf("height %q: %v", v, err)
		}
	}
	t.Chdir(root)
	if _, err := cacheRoot(); err == nil {
		t.Fatal("accepted the checkout as the cache")
	}
}

func TestEvidenceIsolation(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	if err := os.Symlink(home, filepath.Join(root, "evidence")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPGRADE_OFFLINE", "1")
	if err := rehearse(t.Context(), root, &checkpoint.Entry{}); err == nil || !strings.Contains(err.Error(), "evidence") {
		t.Fatalf("expected invalid evidence directory, got %v", err)
	}
	files, err := os.ReadDir(home)
	if err != nil || len(files) != 0 {
		t.Fatalf("wrote into symlink destination: %v, %v", files, err)
	}
}
