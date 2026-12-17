package checkpoint

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
)

// VerifyInputs pins the offline replay bundle to this checkpoint. The Kava
// replay process separately verifies Comet blocks, commits and validators.
func (e *Entry) VerifyInputs() error {
	var bundle Entry
	sum, err := readJSON(filepath.Join(e.Inputs, manifest), &bundle)
	if err != nil {
		return err
	}
	if bundle.Chain != e.Chain || bundle.Height != e.Height ||
		bundle.BlockID != e.BlockID || bundle.AppHash != e.AppHash {
		return fmt.Errorf("replay manifest does not match checkpoint %d", e.Height)
	}
	if e.InputsSHA256 != "" && sum != e.InputsSHA256 {
		return fmt.Errorf("replay manifest changed for checkpoint %d", e.Height)
	}
	if err := verifyBundle(e.Inputs, bundle.Files); err != nil {
		return err
	}
	for _, offset := range []int64{1, 2} {
		if err := e.verifyReference(offset); err != nil {
			return err
		}
	}
	e.InputsSHA256 = sum
	return nil
}

func verifyBundle(dir string, files map[string]string) error {
	want := []string{
		"block-0.json", "block-1.json", "block-2.json", "block-3.json", "block-4.json",
		"validators-0.json", "validators-1.json", "validators-2.json", "validators-3.json",
		"header-1.json", "header-2.json",
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read replay directory: %w", err)
	}
	if len(entries) != len(want)+1 || len(files) != len(want) {
		return fmt.Errorf("wrong replay file count in %s", dir)
	}
	for _, d := range entries {
		if !d.Type().IsRegular() {
			return fmt.Errorf("unexpected replay entry %s", d.Name())
		}
	}
	for _, name := range want {
		if err := verifyFile(filepath.Join(dir, name), files[name]); err != nil {
			return err
		}
	}
	return nil
}

func (e *Entry) verifyReference(offset int64) error {
	var header map[string]any
	var block struct {
		Block struct {
			Header map[string]any `json:"header"`
		} `json:"block"`
	}
	path := func(kind string) string {
		return filepath.Join(e.Inputs, fmt.Sprintf("%s-%d.json", kind, offset))
	}
	if _, err := readJSON(path("header"), &header); err != nil {
		return err
	}
	if _, err := readJSON(path("block"), &block); err != nil {
		return err
	}
	height := e.Height + offset
	appHash, _ := header["app_hash"].(string)
	if header["chain_id"] != ChainID || header["height"] != strconv.FormatInt(height, 10) ||
		!validHash(appHash) || !reflect.DeepEqual(header, block.Block.Header) {
		return fmt.Errorf("invalid replay header at height %d", height)
	}
	if offset == 1 {
		var reference map[string]any
		if err := json.Unmarshal(e.Header, &reference); err != nil {
			return fmt.Errorf("decode checkpoint header: %w", err)
		}
		if !reflect.DeepEqual(header, reference) {
			return fmt.Errorf("replay header at height %d differs from checkpoint", height)
		}
	}
	return nil
}
