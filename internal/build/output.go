package build

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
)

const manifestName = ".hecl-output.json"

type manifest struct {
	Files []string `json:"files"`
}

// Write puts files into dir. Only files listed in a previous build's manifest
// are ever removed or overwritten, so state and .terraform/ are left alone.
func Write(dir string, files map[string][]byte) error {
	var old manifest
	data, err := os.ReadFile(filepath.Join(dir, manifestName))
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &old); err != nil {
			return fmt.Errorf("%s is corrupt: %w", filepath.Join(dir, manifestName), err)
		}
	case os.IsNotExist(err):
		if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
			return fmt.Errorf("%s is not empty and was not created by hecl; choose another output directory", dir)
		}
	default:
		return err
	}

	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	// Check everything before touching anything.
	for _, n := range names {
		if slices.Contains(old.Files, n) || filepath.Base(n) == ".terraform.lock.hcl" {
			continue
		}
		have, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(n)))
		if err == nil && !bytes.Equal(have, files[n]) {
			return fmt.Errorf("%s exists in the output directory but was not written by hecl", n)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Record old and new names first, so an interrupted run orphans nothing.
	union := slices.Concat(old.Files, names)
	slices.Sort(union)
	if err := writeManifest(dir, slices.Compact(union)); err != nil {
		return err
	}
	for _, n := range names {
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(n)), files[n]); err != nil {
			return err
		}
	}
	for _, n := range old.Files {
		if _, keep := files[n]; keep || !filepath.IsLocal(filepath.FromSlash(n)) {
			continue
		}
		path := filepath.Join(dir, filepath.FromSlash(n))
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		for p := filepath.Dir(path); p != dir && os.Remove(p) == nil; p = filepath.Dir(p) {
		}
	}
	return writeManifest(dir, names)
}

func writeManifest(dir string, names []string) error {
	data, err := json.MarshalIndent(manifest{Files: names}, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, manifestName), append(data, '\n'))
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".hecl-tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
