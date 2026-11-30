package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

// TestParseDry: the dry run's records, and those of a process the tests
// started, map to the tests that ran: what they reached and infected, the
// scopes they entered, the hit counts. Records outside the files and indices
// known, and malformed ones, are skipped.
func TestParseDry(t *testing.T) {
	var ms []instrument.Mutant
	for _, l := range []int{0, 1, 2, 4} {
		ms = append(ms, instrument.Mutant{Local: l, Key: "k" + string(rune('0'+l))})
	}
	ms = append(ms, instrument.Mutant{Local: -1, Key: "kx"}) // left out (did not compile)
	e := &engine{fileByRel: map[string]*FileState{"p/a.go": {Mutants: ms, Scopes: []instrument.Scope{
		{Probe: 0, Key: "s0"}, {Probe: 2, Key: "s2"}, {Probe: -1, Key: "sx"},
	}}}}
	dir := t.TempDir()
	path := filepath.Join(dir, "dry.txt")
	write := func(p string, lines ...string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(path,
		"F 0 p/a.go",
		"F 1 p/unknown.go",
		"H 0 0 1", // package initialization
		"T TestA",
		"H 0 1 2",
		"H 0 3 9", // local 3 has no mutant
		"I 0 2 1",
		"S 0 2 1",
		"S 0 1 1", // probe 1 has no scope
		"S 0 9 1",
		"C 0 1 5",
		"C 0 1 2",
		"C 0 3 1",
		"H 1 0 1", // a file not instrumented
		"H 7 0 1",
		"H 0 1",
		"",
		"T TestB",
		"T TestA",
		"I 0 4 1",
		"E",
	)
	write(path+".child.1",
		"T TestB",
		"T TestC",
		"F 0 p/a.go",
		"H 0 0 2",
		"H 0 4 9",
		"I 0 2 1",
		"I 0 3 1",
		"S 0 0 1",
		"S 0 1 1",
		"H 5 0 1",
		"H 0 0",
	)
	dr, err := e.parseDry(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dr.files, []string{"p/a.go", "p/unknown.go"}) || !slices.Equal(dr.order, []string{"TestA", "TestB", "TestC"}) {
		t.Errorf("files %v, order %v", dr.files, dr.order)
	}
	for name, want := range map[string][3][]string{
		"":      {{"k0"}, {}, {}},
		"TestA": {{"k1", "k2", "k4"}, {"k2", "k4"}, {"s2"}},
		"TestB": {{"k0", "k1", "k4"}, {"k2"}, {"s0"}},
		"TestC": {{"k0", "k1", "k4"}, {"k2"}, {"s0"}},
	} {
		dt := dr.tests[name]
		if dt == nil {
			t.Errorf("%q: no records", name)
			continue
		}
		for i, got := range [][]string{keysOf(dt.reached), keysOf(dt.infected), keysOf(dt.scopes)} {
			if !slices.Equal(got, want[i]) {
				t.Errorf("%q %s: %v, want %v", name, []string{"reached", "infected", "scopes"}[i], got, want[i])
			}
		}
	}
	if len(dr.counts) != 1 || dr.counts["k1"] != 7 {
		t.Errorf("counts %v, want k1: 7", dr.counts)
	}

	write(path, "F 0 p/a.go", "T TestA", "H 0 0 1")
	if _, err := e.parseDry(path); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Errorf("records without their end: %v", err)
	}
	if _, err := e.parseDry(filepath.Join(dir, "none.txt")); err == nil || !strings.Contains(err.Error(), "no records") {
		t.Errorf("no records: %v", err)
	}
}
