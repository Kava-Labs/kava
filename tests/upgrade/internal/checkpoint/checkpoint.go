// Package checkpoint reads the offline, height-indexed Kava mainnet cache.
// It never opens a database. Only a verified copy may be passed to an app.
package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	ChainID    = "kava_2222-10"
	BaseCommit = "686d591443a1de7c5566bc7d92faf5b56743f25f" // v0.28.2
	manifest   = "manifest.json"
)

// Entry is the checkpoint manifest and its local paths. Treat it as read-only.
// InputsSHA256 is populated by VerifyInputs because the replay bundle is optional.
type Entry struct {
	Height         int64             `json:"height"`
	Chain          string            `json:"chain"`
	Commit         string            `json:"commit"`
	AppHash        string            `json:"app_hash"`
	BlockID        string            `json:"block_id"`
	BlockTime      string            `json:"block_time"`
	Bytes          int64             `json:"bytes"`
	Header         json.RawMessage   `json:"header"`
	Files          map[string]string `json:"files"`
	Home           string            `json:"-"`
	Inputs         string            `json:"-"`
	ManifestSHA256 string            `json:"-"`
	InputsSHA256   string            `json:"-"`
}

type pointer struct {
	Height int64  `json:"height"`
	SHA256 string `json:"sha256"`
}

// Load checks the cache pointer, manifest, H+1 header and file inventory.
// A height of zero selects current.json. A missing entry is always an error.
func Load(root string, height int64) (*Entry, error) {
	if height < 0 {
		return nil, fmt.Errorf("invalid checkpoint height %d", height)
	}
	root, err := canonical(root)
	if err != nil {
		return nil, err
	}
	var p pointer
	if _, err := readJSON(filepath.Join(root, "current.json"), &p); err != nil {
		return nil, err
	}
	if height != 0 && p.Height != height {
		history := filepath.Join(root, "history", fmt.Sprintf("%d.json", height))
		p = pointer{}
		if _, err := readJSON(history, &p); err != nil {
			return nil, err
		}
	}
	if p.Height <= 0 || (height != 0 && height != p.Height) {
		return nil, fmt.Errorf("invalid checkpoint pointer to height %d", p.Height)
	}

	dir := strconv.FormatInt(p.Height, 10)
	base := filepath.Join(root, "checkpoints", dir)
	var e Entry
	sum, err := readJSON(filepath.Join(base, manifest), &e)
	if err != nil {
		return nil, err
	}
	if sum != p.SHA256 || e.Height != p.Height || e.Chain != ChainID || e.Commit != BaseCommit {
		return nil, fmt.Errorf("checkpoint %d manifest does not match pointer, chain or base commit", p.Height)
	}
	if _, err := time.Parse(time.RFC3339Nano, e.BlockTime); err != nil {
		return nil, fmt.Errorf("checkpoint block time: %w", err)
	}
	if err := e.checkHeader(); err != nil {
		return nil, err
	}
	e.Home = filepath.Join(base, "home")
	e.Inputs = filepath.Join(root, "replay", dir)
	e.ManifestSHA256 = sum
	if err := e.checkHome(e.Home, false); err != nil {
		return nil, err
	}
	return &e, nil
}

// Comet publishes H's committed application hash in the next block.
func (e *Entry) checkHeader() error {
	var h struct {
		Chain       string `json:"chain_id"`
		Height      int64  `json:"height,string"`
		AppHash     string `json:"app_hash"`
		LastBlockID struct {
			Hash string `json:"hash"`
		} `json:"last_block_id"`
	}
	if err := json.Unmarshal(e.Header, &h); err != nil {
		return fmt.Errorf("checkpoint header: %w", err)
	}
	if h.Chain != ChainID || h.Height != e.Height+1 ||
		!validHash(e.AppHash) || h.AppHash != e.AppHash ||
		!validHash(e.BlockID) || h.LastBlockID.Hash != e.BlockID {
		return fmt.Errorf("checkpoint %d disagrees with H+1 header", e.Height)
	}
	return nil
}

func validHash(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == sha256.Size*2 && err == nil
}

func canonical(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("absolute path: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}
	return resolved, nil
}

func noSymlinks(path string) error {
	resolved, err := canonical(path)
	if err != nil {
		return err
	}
	if resolved != path {
		return fmt.Errorf("unexpected symlink in %s", path)
	}
	return nil
}

func readJSON(path string, v any) (string, error) {
	if err := noSymlinks(path); err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("inspect JSON file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular file at %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read JSON file: %w", err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return "", fmt.Errorf("decode %s: %w", path, err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}
