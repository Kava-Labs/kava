package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

//go:embed Dockerfile
var dockerfile []byte

const (
	commonProbe    = "app/upgrade_replay_test.go"
	candidateProbe = "app/upgrade_replay_candidate_test.go"
)

type source struct {
	dir, commit, goVersion, digest string
}

func git(ctx context.Context, args ...string) ([]byte, error) {
	// #nosec G702 -- Fixed Git subcommands. Refs follow --end-of-options and no shell is involved.
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

// stageSource takes only chain code and its embedded contracts. Neither a node
// home nor the rest of the checkout should ever enter the Docker build context.
// A nonempty ref always selects the immutable tree, ignoring local changes.
func stageSource(ctx context.Context, dir, ref string) (source, error) {
	revision := ref
	if revision == "" {
		revision = "HEAD"
	}
	out, err := git(ctx, "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return source{}, fmt.Errorf("resolve local revision %q (check fetch depth): %w", revision, err)
	}
	src := source{dir: dir, commit: strings.TrimSpace(string(out))}
	if err := os.Mkdir(dir, privateDir); err != nil {
		return source{}, fmt.Errorf("create build context: %w", err)
	}
	paths := []string{"go.mod", "go.sum", "app", "client", "cmd", "x"}
	if ref == "" {
		err = stageCheckout(ctx, dir, paths)
	} else {
		err = stageArchive(ctx, dir, src.commit, paths)
	}
	if err != nil {
		return source{}, err
	}
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return source{}, fmt.Errorf("read go.mod: %w", err)
	}
	src.goVersion, err = toolchain(mod)
	return src, err
}

func toolchain(mod []byte) (string, error) {
	for _, prefix := range []string{"toolchain[ \\t]+go", "go[ \\t]+"} {
		match := regexp.MustCompile("(?m)^" + prefix + `(1\.\d+\.\d+)\s*(?://.*)?$`).FindSubmatch(mod)
		if match != nil {
			return string(match[1]), nil
		}
	}
	return "", errors.New("go.mod must pin a full Go toolchain version")
}

func buildInput(name string) bool {
	if !filepath.IsLocal(name) || filepath.Clean(name) != name {
		return false
	}
	return name == "go.mod" || name == "go.sum" || strings.HasSuffix(name, ".go") ||
		(strings.HasPrefix(name, "x/evmutil/types/ethermint_json/") && strings.HasSuffix(name, ".json"))
}

func stageFile(dir, name string, data []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open build directory: %w", err)
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(name), privateDir); err != nil {
		return fmt.Errorf("stage %s: %w", name, err)
	}
	if err := root.WriteFile(name, data, privateFile); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}

func stageCheckout(ctx context.Context, dir string, paths []string) error {
	args := []string{"ls-files", "-z", "--cached", "--others", "--exclude-standard", "--"}
	out, err := git(ctx, append(args, paths...)...)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(".")
	if err != nil {
		return fmt.Errorf("open checkout: %w", err)
	}
	defer root.Close()
	for name := range strings.SplitSeq(string(out), "\x00") {
		if !buildInput(name) {
			continue
		}
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue // Local deletion of a tracked file.
		}
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("expected regular source file %q", name)
		}
		data, err := root.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read checkout: %w", err)
		}
		if err := stageFile(dir, name, data); err != nil {
			return err
		}
	}
	return nil
}

func stageArchive(ctx context.Context, dir, commit string, paths []string) error {
	out, err := git(ctx, append([]string{"archive", "--format=tar", commit, "--"}, paths...)...)
	if err != nil {
		return err
	}
	reader := tar.NewReader(bytes.NewReader(out))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read Git archive: %w", err)
		}
		if !buildInput(header.Name) {
			continue
		}
		if header.Typeflag != tar.TypeReg {
			return fmt.Errorf("expected regular file in Git archive: %q", header.Name)
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			return fmt.Errorf("read archived file: %w", err)
		}
		if err := stageFile(dir, header.Name, data); err != nil {
			return err
		}
	}
}

// Fingerprint exactly what Docker receives, including the shared test adapter
// added to the old checkout. Local edits must invalidate the cached image.
func (src *source) fingerprint() error {
	if err := stageFile(src.dir, "Dockerfile", dockerfile); err != nil {
		return err
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n", src.commit, src.goVersion)
	root, err := os.OpenRoot(src.dir)
	if err != nil {
		return fmt.Errorf("open source for fingerprinting: %w", err)
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := root.ReadFile(path)
		if err != nil {
			return fmt.Errorf("fingerprint: %w", err)
		}
		fmt.Fprintf(h, "%s\x00%x\n", path, sha256.Sum256(data))
		return nil
	})
	if err != nil {
		return fmt.Errorf("hash build context: %w", err)
	}
	src.digest = fmt.Sprintf("%x", h.Sum(nil))
	return nil
}
