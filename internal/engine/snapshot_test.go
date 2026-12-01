package engine

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadSnapshot: a snapshot that cannot be read, is not JSON or is of
// another format version is an empty one; one without some maps gets them.
func TestLoadSnapshot(t *testing.T) {
	dir := t.TempDir()
	empty := func(s *Snapshot) bool {
		return s.Hashes != nil && s.Packages != nil && s.Tests != nil && s.Binaries != nil && s.Mutants != nil &&
			len(s.Mutants) == 0 && s.Env == ""
	}
	for name, content := range map[string]string{
		"not json":      "{",
		"other version": `{"version": 99, "env": "x", "mutants": {"k": {"status": "Killed"}}}`,
		"no maps":       `{"version": 1, "env": "x", "hashes": null, "packages": null, "tests": null, "binaries": null, "mutants": null}`,
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		s := loadSnapshot(path)
		if name == "no maps" {
			if s.Env != "x" || s.CoverageRev != 0 || s.Hashes == nil || s.Packages == nil || s.Tests == nil || s.Binaries == nil || s.Mutants == nil {
				t.Errorf("%s: %+v", name, s)
			}
			continue
		}
		if !empty(s) {
			t.Errorf("%s: %+v, want an empty snapshot", name, s)
		}
	}
	if !empty(loadSnapshot(filepath.Join(dir, "missing"))) {
		t.Error("missing: not empty")
	}
}

// TestSaveFails: a snapshot that cannot be written says why.
func TestSaveFails(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := newSnapshot().save(filepath.Join(file, "snapshot.json")); err == nil {
		t.Error("saved under a file")
	}
	if err := os.Mkdir(filepath.Join(dir, "snapshot.json.tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := newSnapshot().save(filepath.Join(dir, "snapshot.json")); err == nil {
		t.Error("saved over a directory")
	}
}
