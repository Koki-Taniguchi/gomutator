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
	// Starts is set for a Go file that names a function that starts a
	// process without package os/exec (startsProcess).
	Starts bool `json:"starts,omitempty"`
}

// PkgState is the instrumentation of a package.
type PkgState struct {
	InputHash string       `json:"inputHash"`
	Files     []*FileState `json:"files"`
	DeclHash  string       `json:"declHash"`
	// InitHash is the order its variables are initialized in
	// (instrument.InitOrderHash), which DeclHash takes in.
	InitHash string `json:"initHash"`
	// TestInitHash is the same with its test files, as its own test binary
	// builds it (testVariant); "" for a package whose tests are not run. It
	// counts for the tests of that binary alone (testStates), not in
	// DeclHash: the other binaries link the package without its test files.
	TestInitHash string `json:"testInitHash,omitempty"`
	// TestHash is of what TestInitHash, Hidden, Taken and Differs are read
	// from: the package's inputs, its test files with what they import,
	// and the files this build leaves out.
	TestHash string `json:"testHash"`
	// Hidden are the names of the universe that the files a build adds to
	// the package's block declare for it (blockNames: its test files, the
	// files another system or tag has), HiddenUsed those of them its code
	// uses: the declarations that do are not mutated.
	Hidden     []string `json:"hidden,omitempty"`
	HiddenUsed []string `json:"hiddenUsed,omitempty"`
	// Taken are the identifiers of those files that start as the names
	// gomutator makes up do: its names in the package start otherwise.
	Taken []string `json:"taken,omitempty"`
	// Differs are the declarations that mean another thing where the
	// package is built with its test files (testVariant), but for those
	// HiddenUsed has already: not mutated either. The instrumentation is
	// kept while the set is.
	Differs []string `json:"differs,omitempty"`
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
	// Kids is set, for all the tests of a binary, when the binary started a
	// process, waited for or not (the host's records, where the system
	// tells: rt/host, startedKids), or, where it may start one (commands),
	// when its test log names a program (startedProcess). Of all of them:
	// the system tells of a process as it is waited for, by a test that
	// need not be the one that started it, nor the one that read what it
	// wrote. What the process read is in no test log; and it may have
	// linked instrumented packages without being able to say what it
	// reached (no call of Sys), so the test is run for every mutant of the
	// packages that cannot give the call (partialTests).
	Kids bool `json:"kids,omitempty"`
	// Subs are the first-level subtests of a slow test that the runtime saw,
	// in the order they ran, and Body what the test reached outside them.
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
	// again, or there was no test log to read (TestMain removed it): what
	// those read, or the later calls, is not in the test log, so the binary
	// collects coverage again at every run.
	Children bool `json:"children,omitempty"`
	// Kids is set when one of its tests has Kids: what the processes they
	// started read is in no test log, so the binary collects coverage
	// again at every run, as with Children.
	Kids bool `json:"kids,omitempty"`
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
	// WholePkgs lists the packages whose binaries ran all their tests (opaque
	// TestMain, inter-test dependency, or ordered Example killer): Covering
	// holds every test of each listed package, and reuse requires those
	// packages' test sets and fingerprints to remain unchanged without forcing
	// other packages in Covering to be treated as whole.
	WholePkgs []string `json:"wholePkgs,omitempty"`
}

func newSnapshot() *Snapshot {
	return &Snapshot{
		Version:  snapshotVersion,
		Hashes:   map[string]FileHash{},
		Packages: map[string]*PkgState{},
		Tests:    map[string]*TestState{},
		Binaries: map[string]*BinaryState{},
		Mutants:  map[string]*MutantState{},
	}
}

func loadSnapshot(path string) *Snapshot {
	b, err := os.ReadFile(path)
	if err != nil {
		return newSnapshot()
	}
	s := newSnapshot()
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
