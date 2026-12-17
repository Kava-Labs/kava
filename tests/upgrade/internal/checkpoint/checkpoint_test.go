package checkpoint

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	current      = "current.json"
	height       = 42
	blockOne     = "block-1.json"
	validatorSet = "validators-0.json"
	appStore     = "data/application.db/CURRENT"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path string, data []byte) string {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o700))
	must(t, os.WriteFile(path, data, 0o600))
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func writeJSON(t *testing.T, path string, obj any) string {
	t.Helper()
	data, err := json.Marshal(obj)
	must(t, err)
	return write(t, path, data)
}

func publish(t *testing.T, root string, e *Entry) {
	t.Helper()
	sum := writeJSON(t, filepath.Join(filepath.Dir(e.Home), manifest), e)
	writeJSON(t, filepath.Join(root, current), pointer{Height: e.Height, SHA256: sum})
}

// Tiny closed-store placeholders and unsigned RPC fixtures. No real node, key,
// network connection or external cache is needed to exercise the file contract.
func fixture(t *testing.T) (string, *Entry) {
	t.Helper()
	root := t.TempDir()
	e := Entry{
		Height: height, Chain: ChainID, Commit: BaseCommit,
		AppHash: strings.Repeat("A", 64), BlockID: strings.Repeat("B", 64),
		BlockTime: "2026-12-16T23:11:16.546424753Z",
		Home:      filepath.Join(root, "checkpoints", "42", "home"), Inputs: filepath.Join(root, "replay", "42"),
		Files: make(map[string]string),
	}
	for _, name := range []string{
		genesis, appTOML, cfgTOML, appStore, "data/state.db/CURRENT", "data/blockstore.db/CURRENT",
	} {
		e.Files[name] = write(t, filepath.Join(e.Home, name), []byte(name))
		e.Bytes += int64(len(name))
	}
	files := make(map[string]string)
	for i := range 5 {
		header := json.RawMessage(fmt.Sprintf(
			`{"chain_id":%q,"height":"%d","app_hash":%q,"last_block_id":{"hash":%q}}`,
			ChainID, height+i, e.AppHash, e.BlockID,
		))
		if i == 1 {
			e.Header = header
		}
		block := fmt.Sprintf("block-%d.json", i)
		files[block] = writeJSON(t, filepath.Join(e.Inputs, block), map[string]any{
			"block": map[string]any{"header": header},
		})
		if i == 1 || i == 2 {
			name := fmt.Sprintf("header-%d.json", i)
			files[name] = write(t, filepath.Join(e.Inputs, name), header)
		}
		if i < 4 {
			name := fmt.Sprintf("validators-%d.json", i)
			files[name] = write(t, filepath.Join(e.Inputs, name), []byte("[]"))
		}
	}
	writeJSON(t, filepath.Join(e.Inputs, manifest), Entry{
		Height: height, Chain: e.Chain, BlockID: e.BlockID, AppHash: e.AppHash, Files: files,
	})
	publish(t, root, &e)
	return root, &e
}

func TestLoadAndCopy(t *testing.T) {
	root, _ := fixture(t)
	e, err := Load(root, 0)
	must(t, err)
	must(t, e.Verify())
	must(t, e.VerifyInputs())
	if e.Height != height || !validHash(e.ManifestSHA256) || !validHash(e.InputsSHA256) {
		t.Fatal("missing checkpoint identity")
	}
	if err := e.CopyHome(filepath.Join(e.Home, "copy")); err == nil {
		t.Fatal("allowed recursive copy")
	}
	dest := filepath.Join(t.TempDir(), "home")
	must(t, e.CopyHome(dest))
	info, err := os.Stat(dest)
	must(t, err)
	if info.Mode().Perm() != 0o700 {
		t.Fatal("restored home should be private")
	}
	if err := e.CopyHome(dest); err == nil {
		t.Fatal("allowed replacing existing destination")
	}
	write(t, filepath.Join(dest, appStore), []byte("updated"))
	must(t, e.Verify()) // Writing to the copy must leave the checkpoint intact.
}

func TestHistory(t *testing.T) {
	root, _ := fixture(t)
	history := filepath.Join(root, "history")
	must(t, os.Mkdir(history, 0o700))
	must(t, os.Rename(filepath.Join(root, current), filepath.Join(history, "42.json")))
	writeJSON(t, filepath.Join(root, current), pointer{Height: height + 1})
	e, err := Load(root, height)
	must(t, err)
	must(t, e.VerifyInputs())
	for _, h := range []int64{-1, 0, height - 1} {
		if _, err := Load(root, h); err == nil {
			t.Fatalf("accepted unavailable height %d", h)
		}
	}
}

func TestLoadRejectsInvalidCheckpoint(t *testing.T) {
	for name, mutate := range map[string]func(*Entry){
		"chain":            func(e *Entry) { e.Chain = "other" },
		"commit":           func(e *Entry) { e.Commit = "other" },
		"app hash":         func(e *Entry) { e.AppHash = e.BlockID },
		"block ID":         func(e *Entry) { e.BlockID = e.AppHash },
		"block time":       func(e *Entry) { e.BlockTime = "" },
		"wrong byte count": func(e *Entry) { e.Bytes++ },
		"missing store":    func(e *Entry) { delete(e.Files, appStore) },
		"wrong H+1": func(e *Entry) {
			e.Header = []byte(strings.ReplaceAll(string(e.Header), `"43"`, `"42"`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, e := fixture(t)
			mutate(e)
			publish(t, root, e)
			if _, err := Load(root, 0); err == nil {
				t.Fatal("invalid checkpoint accepted")
			}
		})
	}
}

func TestPinnedManifests(t *testing.T) {
	root, original := fixture(t)
	e, err := Load(root, height)
	must(t, err)
	must(t, e.VerifyInputs())
	original.BlockTime = "2026-12-16T23:11:17Z"
	writeJSON(t, filepath.Join(filepath.Dir(original.Home), manifest), original)
	if _, err := Load(root, height); err == nil {
		t.Fatal("changed manifest accepted")
	}
	if err := e.Verify(); err == nil {
		t.Fatal("checkpoint manifest changed after loading")
	}
	path := filepath.Join(original.Inputs, manifest)
	var bundle Entry
	_, err = readJSON(path, &bundle)
	must(t, err)
	bundle.BlockTime = original.BlockTime
	writeJSON(t, path, bundle)
	if err := e.VerifyInputs(); err == nil {
		t.Fatal("replay manifest changed after verification")
	}
}

func TestVerifyAndRestoreRejectCorruption(t *testing.T) {
	root, _ := fixture(t)
	e, err := Load(root, 0)
	must(t, err)
	path := filepath.Join(e.Home, appStore)
	write(t, path, []byte(strings.Repeat("x", len(appStore))))
	if err := e.Verify(); err == nil {
		t.Fatal("missed same-size corruption")
	}
	parent := t.TempDir()
	if err := e.CopyHome(filepath.Join(parent, "copy")); err == nil {
		t.Fatal("copied corrupt home")
	}
	entries, err := os.ReadDir(parent)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("published or leaked incomplete restore")
	}
	must(t, os.Remove(path))
	must(t, os.Symlink(filepath.Join(e.Home, genesis), path))
	if err := e.Verify(); err == nil {
		t.Fatal("accepted symlink")
	}
}

func TestRejectEvenManifestedKeys(t *testing.T) {
	root, e := fixture(t)
	key := "config/priv_validator_key.json"
	e.Files[key] = write(t, filepath.Join(e.Home, key), []byte(key))
	e.Bytes += int64(len(key))
	publish(t, root, e)
	if _, err := Load(root, 0); err == nil {
		t.Fatal("accepted validator key")
	}
}

func TestReplayCorruption(t *testing.T) {
	for _, name := range []string{"missing", "changed", "extra", "symlink", "header difference", "reference", "identity"} {
		t.Run(name, func(t *testing.T) {
			root, _ := fixture(t)
			e, err := Load(root, 0)
			must(t, err)
			path := filepath.Join(e.Inputs, validatorSet)
			var bundle Entry
			marker := filepath.Join(e.Inputs, manifest)
			_, err = readJSON(marker, &bundle)
			must(t, err)
			switch name {
			case "missing":
				must(t, os.Remove(path))
			case "changed":
				write(t, path, []byte("{}"))
			case "extra":
				write(t, filepath.Join(e.Inputs, "extra"), nil)
			case "symlink":
				must(t, os.Remove(path))
				must(t, os.Symlink(filepath.Join(e.Inputs, "validators-1.json"), path))
			case "header difference":
				bundle.Files[blockOne] = write(t, filepath.Join(e.Inputs, blockOne), []byte("{}"))
			case "reference":
				e.Header = []byte(`{}`)
			case "identity":
				bundle.Height++
			}
			writeJSON(t, marker, bundle)
			if err := e.VerifyInputs(); err == nil || e.InputsSHA256 != "" {
				t.Fatal("invalid replay inputs accepted")
			}
		})
	}
}
