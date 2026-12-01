package engine

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

const snapshotVersion = 1

// Snapshot is everything a later run reuses. Paths are relative to the module
// root, so a snapshot restored in another checkout stays valid.
type Snapshot struct {
	Version int    `json:"version"`
	Env     string `json:"env"`
	// CoverageRev is coverageRev when the snapshot was written (0 before
	// gomutator 0.1.1).
	CoverageRev int `json:"coverageRev"`
	// Inputs hashes every input of a run; equal inputs mean nothing to do.
	Inputs   string                  `json:"inputs"`
	Hashes   map[string]FileHash     `json:"fileHashes"`
	Packages map[string]*PkgState    `json:"packages"`
	Tests    map[string]*TestState   `json:"tests"`
	Binaries map[string]*BinaryState `json:"binaries"`
	Mutants  map[string]*MutantState `json:"mutants"`
}

// FileHash caches a file's content hash by size, modification time and
// change time (changeTime).
type FileHash struct {
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"`
	CTime   int64  `json:"ctime,omitempty"`
	Hash    string `json:"hash"`
}

// PkgState is the instrumentation of a package.
type PkgState struct {
	InputHash string       `json:"inputHash"`
	Files     []*FileState `json:"files"`
	DeclHash  string       `json:"declHash"`
}

// FileState is the instrumentation of one source file.
type FileState struct {
	Rel      string              `json:"rel"`
	Tag      string              `json:"tag"`
	DeclHash string              `json:"declHash"`
	Mutants  []instrument.Mutant `json:"mutants"`
	Scopes   []instrument.Scope  `json:"scopes"`
	Out      string              `json:"out"` // overlay file, relative to the cache dir
	result   *instrument.FileResult
}

// TestState is what the dry run recorded for one top-level test.
type TestState struct {
	Pkg  string `json:"pkg"`
	Name string `json:"name"`
	File string `json:"file"`
	Line int    `json:"line"`
	Hash string `json:"hash"`
	// Fingerprint hashes the test with every function it ran (and the
	// declarations of the packages in its binary): a verdict that test gave
	// still holds while the fingerprint is the same.
	Fingerprint string   `json:"fingerprint"`
	Duration    float64  `json:"duration"` // seconds
	Scopes      []string `json:"scopes,omitempty"`
	Reached     []string `json:"reached,omitempty"`
	Infected    []string `json:"infected,omitempty"`
	// Subs are the first-level subtests of a slow test in the order they
	// ran, and Body what the test reached in its own code, outside its
	// subtests. Both are empty when a subtest ran unobserved.
	Subs []SubTest `json:"subs,omitempty"`
	Body []string  `json:"body,omitempty"`
}

// SubTest is what a first-level subtest reached in the dry run.
type SubTest struct {
	Name     string   `json:"name"` // the part after "Test/"
	Duration float64  `json:"duration"`
	Reached  []string `json:"reached,omitempty"`
	Infected []string `json:"infected,omitempty"`
}

// BinaryState is what the dry run of a test binary recorded outside tests.
type BinaryState struct {
	Files    []string `json:"files"` // instrumented files linked into the binary
	Reached  []string `json:"reached,omitempty"`
	Infected []string `json:"infected,omitempty"`
	// Scopes are the functions run outside tests (during initialization);
	// nil in snapshots written before it was recorded.
	Scopes  []string `json:"scopes"`
	Startup float64  `json:"startup"` // seconds spent outside tests
	// Reads are what its tests read besides the module's files (files,
	// environment variables) with their hashes, and Modules the hash of
	// the modules it links (inputs.go).
	Reads   map[string]string `json:"reads,omitempty"`
	Modules string            `json:"modules"`
	// Partial is set when the records were written at m.Run(), TestMain
	// ending another way: the binary collects coverage again, and the
	// verdicts of its mutants are not reused.
	Partial bool `json:"partial,omitempty"`
	// Children is set when its tests started instrumented processes (a
	// command they run, the binary run again), or TestMain called m.Run()
	// again: what those read, or the later calls, is not in the test log,
	// so the binary collects coverage again at every run.
	Children bool `json:"children,omitempty"`
}

// MutantState is a mutant's last verdict.
type MutantState struct {
	Status    string            `json:"status"`
	Reason    string            `json:"reason,omitempty"`
	ScopeHash string            `json:"scopeHash"`
	Killer    string            `json:"killer,omitempty"`
	Covering  map[string]string `json:"covering,omitempty"` // test id -> test fingerprint when run; the killer's only for a kill by a test
	Duration  float64           `json:"duration,omitempty"`
	Hits      int64             `json:"hits,omitempty"`
	// Entered are the scopes its runs entered beyond what the fingerprints
	// of its killer or covering tests hash, with their hashes then; Blind is
	// set when a run did not record them, or may not have recorded all it
	// read (the verdict is not reused).
	Entered map[string]string `json:"entered,omitempty"`
	Blind   bool              `json:"blind,omitempty"`
	// Reads are what its runs read beyond what the dry run saw its tests'
	// binaries read, with their hashes then: what their test logs hold,
	// written as m.Run() returns, without what the processes the tests
	// start read.
	Reads map[string]string `json:"reads,omitempty"`
	// Whole is set when the binary's tests all ran (the tests selected
	// failed without the mutant): Covering holds them all, and the verdict
	// holds while they are the same, and no other.
	Whole bool `json:"whole,omitempty"`
}

func newSnapshot() *Snapshot {
	return &Snapshot{
		Version:     snapshotVersion,
		CoverageRev: coverageRev,
		Hashes:      map[string]FileHash{},
		Packages:    map[string]*PkgState{},
		Tests:       map[string]*TestState{},
		Binaries:    map[string]*BinaryState{},
		Mutants:     map[string]*MutantState{},
	}
}

func loadSnapshot(path string) *Snapshot {
	b, err := os.ReadFile(path)
	if err != nil {
		return newSnapshot()
	}
	s := newSnapshot()
	s.CoverageRev = 0 // absent from snapshots before gomutator 0.1.1
	if json.Unmarshal(b, s) != nil || s.Version != snapshotVersion {
		return newSnapshot()
	}
	if s.Hashes == nil {
		s.Hashes = map[string]FileHash{}
	}
	if s.Packages == nil {
		s.Packages = map[string]*PkgState{}
	}
	if s.Tests == nil {
		s.Tests = map[string]*TestState{}
	}
	if s.Binaries == nil {
		s.Binaries = map[string]*BinaryState{}
	}
	if s.Mutants == nil {
		s.Mutants = map[string]*MutantState{}
	}
	return s
}

// runVerdicts keeps of an older snapshot the file hashes and the verdicts
// that came from running mutants; its instrumentation and coverage are out of
// date (coverageRev). A kept verdict is reused only where the new coverage and
// fingerprints support it (reusable). Decided verdicts (not reached, not
// infected) go: they hold only for the coverage they were decided on.
func (s *Snapshot) runVerdicts() *Snapshot {
	n := newSnapshot()
	n.Hashes = s.Hashes
	for k, m := range s.Mutants {
		if m.Status == Killed || m.Status == Timeout || m.Status == Survived && m.Reason == "" {
			n.Mutants[k] = m
		}
	}
	return n
}

// save writes the snapshot atomically.
func (s *Snapshot) save(path string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
