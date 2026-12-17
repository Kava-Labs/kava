package checkpoint

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

// Only public node config and closed RocksDB/GoLevelDB files may enter a replay.
// In particular, never copy validator keys, signing state or peer identities.
var (
	storeDir  = regexp.MustCompile(`^data/(application|blockstore|state|evidence)\.db$`)
	storeFile = regexp.MustCompile(`^(CURRENT(\.bak)?|[0-9]+\.(log|ldb|sst)|LOCK|LOG(\.old\.[0-9]+)?|` +
		`MANIFEST-[0-9]+|IDENTITY|OPTIONS-[0-9]+)$`)
)

const (
	genesis = "config/genesis.json"
	appTOML = "config/app.toml"
	cfgTOML = "config/config.toml"
)

// Verify rechecks the pinned manifest and streams each file through SHA-256.
// A concurrent refresh may advance current.json but must never change this entry.
func (e *Entry) Verify() error {
	sum, err := readJSON(filepath.Join(filepath.Dir(e.Home), manifest), &Entry{})
	if err != nil {
		return err
	}
	if sum != e.ManifestSHA256 {
		return fmt.Errorf("checkpoint manifest changed for height %d", e.Height)
	}
	return e.checkHome(e.Home, true)
}

func (e *Entry) checkHome(home string, hash bool) error {
	if err := noSymlinks(home); err != nil {
		return err
	}
	for _, name := range []string{
		genesis, appTOML, cfgTOML,
		"data/application.db/CURRENT", "data/blockstore.db/CURRENT", "data/state.db/CURRENT",
	} {
		if _, ok := e.Files[name]; !ok {
			return fmt.Errorf("checkpoint missing %s", name)
		}
	}

	var size int64
	count := 0
	err := fs.WalkDir(os.DirFS(home), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name == "." || name == "config" || name == "data" || storeDir.MatchString(name) {
				return nil
			}
			return fmt.Errorf("unexpected directory %s", name)
		}
		if !allowedFile(name) || !d.Type().IsRegular() || !validHash(e.Files[name]) {
			return fmt.Errorf("unexpected checkpoint file or invalid digest for %s", name)
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("inspect %s: %w", name, err)
		}
		count++
		size += info.Size()
		if hash {
			return verifyFile(filepath.Join(home, name), e.Files[name])
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("check %s: %w", home, err)
	}
	if count != len(e.Files) || size != e.Bytes || size <= 0 {
		return fmt.Errorf("checkpoint file count or byte total differs from manifest (%d files, %d bytes)", count, size)
	}
	return nil
}

func allowedFile(name string) bool {
	switch name {
	case genesis, appTOML, cfgTOML:
		return true
	default:
		return storeDir.MatchString(filepath.Dir(name)) && storeFile.MatchString(filepath.Base(name))
	}
}

func verifyFile(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open checkpoint file: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash %s: %w", path, err)
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != want {
		return fmt.Errorf("checksum mismatch for %s", path)
	}
	return nil
}

// CopyHome restores to a new directory, publishing it only after rehashing
// the copy. Replaying in place or hard-linking would mutate the checkpoint.
func (e *Entry) CopyHome(dest string) error {
	parent, err := canonical(filepath.Dir(dest))
	if err != nil {
		return err
	}
	dest = filepath.Join(parent, filepath.Base(dest))
	for _, base := range []string{filepath.Dir(filepath.Dir(e.Home)), filepath.Dir(e.Inputs)} {
		rel, err := filepath.Rel(base, dest)
		if err != nil || filepath.IsLocal(rel) {
			return fmt.Errorf("cannot restore inside %s", base)
		}
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		return fmt.Errorf("restore destination must not exist: %s", dest)
	}
	if err := e.checkHome(e.Home, false); err != nil {
		return err
	}
	var stats syscall.Statfs_t
	if err := syscall.Statfs(parent, &stats); err != nil {
		return fmt.Errorf("inspect free space: %w", err)
	}
	if e.Bytes <= 0 || stats.Bsize <= 0 || uint64(e.Bytes)/uint64(stats.Bsize) >= stats.Bavail {
		return fmt.Errorf("insufficient free space for %d bytes in %s", e.Bytes, parent)
	}
	tmp, err := os.MkdirTemp(parent, ".restore-*")
	if err != nil {
		return fmt.Errorf("create private restore directory: %w", err)
	}
	defer os.RemoveAll(tmp)
	if err := os.CopyFS(tmp, os.DirFS(e.Home)); err != nil {
		return fmt.Errorf("copy checkpoint: %w", err)
	}
	if err := e.checkHome(tmp, true); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return fmt.Errorf("publish restored home: %w", err)
	}
	return nil
}
