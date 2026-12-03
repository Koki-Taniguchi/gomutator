package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestPlanRunsMatchesSelectionPrecondition verifies that the Go scheduler
// planRuns produces a flattening that is a permutation of cands, matching the
// inclusion preconditions (hcov, hsub) of GomutatorSpec.Selection.
func TestPlanRunsMatchesSelectionPrecondition(t *testing.T) {
	tests := map[string]*TestState{
		"p#TestFast1": {Pkg: "p", Name: "TestFast1", Duration: 0.01},
		"p#TestFast2": {Pkg: "p", Name: "TestFast2", Duration: 0.02},
		"p#TestSlow1": {Pkg: "p", Name: "TestSlow1", Duration: 0.30},
		"p#TestSlow2": {Pkg: "p", Name: "TestSlow2", Duration: 0.80},
		"q#TestOther": {Pkg: "q", Name: "TestOther", Duration: 0.15},
	}
	bins := map[string]*BinaryState{
		"p": {Startup: 0.05},
		"q": {Startup: 0.05},
	}
	cands := []string{"p#TestFast1", "p#TestFast2", "p#TestSlow1", "p#TestSlow2", "q#TestOther"}
	for _, tc := range []struct {
		name     string
		killer   string
		siblings []string
	}{
		{"no_hints", "", nil},
		{"with_killer", "p#TestSlow1", nil},
		{"with_siblings", "", []string{"p#TestFast2", "q#TestOther"}},
		{"with_both", "p#TestSlow2", []string{"p#TestSlow2", "p#TestFast1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := planRuns(cands, tc.killer, tc.siblings, tests, bins)
			var flat []string
			for _, r := range runs {
				for _, n := range r.names {
					flat = append(flat, testID(r.pkg, n))
				}
			}
			want := slices.Clone(cands)
			slices.Sort(flat)
			slices.Sort(want)
			if !slices.Equal(flat, want) {
				t.Errorf("planRuns flattened = %v, want permutation of %v", flat, want)
			}
		})
	}
}

type goTestJSONEvent struct {
	Action      string `json:"Action"`
	Package     string `json:"Package"`
	Test        string `json:"Test"`
	FailedBuild string `json:"FailedBuild"`
}

// evalPlainGoTest runs `go test -json -count=1` on an independent copy of
// workDir (entering modSubDir if non-empty) with oldSub -> newSub applied
// directly to mutFile. Build/compile errors or setup failures return a non-nil
// error instead of being conflated with Killed.
func evalPlainGoTest(workDir, modSubDir, mutFile, oldSub, newSub string, patterns, extraEnv []string) (string, error) {
	handDir, err := os.MkdirTemp("", "gomutator-plain-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(handDir) }()

	err = filepath.WalkDir(workDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(workDir, path)
		if err != nil {
			return err
		}
		if filepath.Base(rel) == ".gomutator" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		dst := filepath.Join(handDir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		return "", err
	}

	runDir := handDir
	if modSubDir != "" {
		runDir = filepath.Join(handDir, modSubDir)
	}
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}

	runJSON := func() (string, error) {
		args := append([]string{"test", "-json", "-count=1"}, patterns...)
		cmd := exec.Command("go", args...)
		cmd.Dir = runDir
		cmd.Env = withPWD(append(os.Environ(), extraEnv...), runDir)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		runErr := cmd.Run()

		var sawBuildFail, sawPkgPass, sawPkgFail, sawTestFail bool
		for line := range bytes.Lines(stdout.Bytes()) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var ev goTestJSONEvent
			if uerr := json.Unmarshal(trimmed, &ev); uerr != nil {
				return "", fmt.Errorf("non-JSON line from go test -json (%v): %q\nstderr:\n%s", uerr, trimmed, stderr.String())
			}
			if ev.Action == "build-fail" || ev.FailedBuild != "" {
				sawBuildFail = true
			}
			if ev.Action == "pass" && ev.Test == "" {
				sawPkgPass = true
			}
			if ev.Action == "fail" && ev.Test == "" {
				sawPkgFail = true
			}
			if ev.Action == "fail" && ev.Test != "" {
				sawTestFail = true
			}
		}
		if sawBuildFail {
			return "", fmt.Errorf("plain go test failed to build:\n%s\n%s", stdout.String(), stderr.String())
		}
		if runErr == nil {
			if !sawPkgPass || sawPkgFail || sawTestFail {
				return "", fmt.Errorf("plain go test exited 0 without clean package pass:\n%s\n%s", stdout.String(), stderr.String())
			}
			return Survived, nil
		}
		if !sawPkgFail && !sawTestFail {
			return "", fmt.Errorf("plain go test failed outside test execution (%v):\n%s\n%s", runErr, stdout.String(), stderr.String())
		}
		return Killed, nil
	}

	baseStatus, err := runJSON()
	if err != nil {
		return "", fmt.Errorf("baseline error: %w", err)
	}
	if baseStatus != Survived {
		return "", fmt.Errorf("baseline did not pass: got %s", baseStatus)
	}

	target := filepath.Join(runDir, mutFile)
	b, err := os.ReadFile(target)
	if err != nil {
		return "", err
	}
	s := string(b)
	if n := strings.Count(s, oldSub); n != 1 {
		return "", fmt.Errorf("%s contains %q %d times, want 1", mutFile, oldSub, n)
	}
	if err := os.WriteFile(target, []byte(strings.Replace(s, oldSub, newSub, 1)), 0o644); err != nil {
		return "", err
	}
	return runJSON()
}

func plainGoTestVerdict(t *testing.T, workDir, modSubDir, mutFile, oldSub, newSub string, patterns, extraEnv []string) string {
	t.Helper()
	v, err := evalPlainGoTest(workDir, modSubDir, mutFile, oldSub, newSub, patterns, extraEnv)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestPlainGoTestVerdictRejectsCompileError covers Review 21 #9: a hand-applied
// mutation that fails to compile must be reported as an oracle build error,
// never mistaken for Killed.
func TestPlainGoTestVerdictRejectsCompileError(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { _ = F(0) }\n",
	})
	v, err := evalPlainGoTest(dir, "", "p/p.go", "x == 0", "missingFunction()", nil, nil)
	if err == nil {
		t.Fatalf("evalPlainGoTest returned (%q, nil) for compile error, want build error", v)
	}
	if !strings.Contains(err.Error(), "failed to build") {
		t.Fatalf("unexpected error %v, want build failure diagnostic", err)
	}
}

// runWithSharedCacheDirNoCache runs gomutator with NoCache=true at the exact
// same CacheDir path used by persistent runs, backing up and restoring any
// existing cache directory so B and C observe identical cache-derived paths
// without B mutating C's snapshot.
func runWithSharedCacheDirNoCache(t *testing.T, dir, cacheDir string, cfgFn func(*Config)) *Result {
	t.Helper()
	backup := filepath.Join(t.TempDir(), "cache-backup")
	hadCache := false
	if _, err := os.Stat(cacheDir); err == nil {
		hadCache = true
		if err := os.Rename(cacheDir, backup); err != nil {
			t.Fatal(err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	defer func() {
		_ = os.RemoveAll(cacheDir)
		if hadCache {
			if err := os.Rename(backup, cacheDir); err != nil {
				t.Fatal(err)
			}
		}
	}()
	return run(t, dir, func(c *Config) {
		c.NoCache = true
		c.CacheDir = cacheDir
		if cfgFn != nil {
			cfgFn(c)
		}
	})
}

// TestThreeWayEquivalence compares three independent oracles for the known
// mutant `x == 0 -> x != 0` across edits:
//   - A: plain `go test -json -count=1` on an independently hand-mutated copy
//   - B: gomutator with --no-cache
//   - C: gomutator reusing a persistent CacheDir across edits
func TestThreeWayEquivalence(t *testing.T) {
	endToEnd(t)

	t.Run("independent_two_tests_order_swap", func(t *testing.T) {
		testABKillA := `package p

import "testing"

func TestUnrelated(t *testing.T) {}

func TestA(t *testing.T) {
	if F(1) {
		t.Fatal("A detects mutant")
	}
}

func TestB(t *testing.T) {
	_ = F(0)
}
`
		testBAKillA := `package p

import "testing"

func TestUnrelated(t *testing.T) {}

func TestB(t *testing.T) {
	_ = F(0)
}

func TestA(t *testing.T) {
	if F(1) {
		t.Fatal("A detects mutant")
	}
}
`
		// Review 21 #7: TestA is weakened so ONLY TestB detects `x != 0`.
		// Dropping TestB from reached/infected causes B and C to return
		// Survived while A returns Killed.
		testBAKillB := `package p

import "testing"

func TestUnrelated(t *testing.T) {}

func TestB(t *testing.T) {
	if !F(0) {
		t.Fatal("B detects mutant")
	}
}

func TestA(t *testing.T) {
	_ = F(1)
}
`
		testABKillB := `package p

import "testing"

func TestUnrelated(t *testing.T) {}

func TestA(t *testing.T) {
	_ = F(1)
}

func TestB(t *testing.T) {
	if !F(0) {
		t.Fatal("B detects mutant")
	}
}
`
		testWeakAB := `package p

import "testing"

func TestUnrelated(t *testing.T) {}

func TestA(t *testing.T) {
	_ = F(1)
}

func TestB(t *testing.T) {
	_ = F(0)
}
`
		testWeakBA := `package p

import "testing"

func TestUnrelated(t *testing.T) {}

func TestB(t *testing.T) {
	_ = F(0)
}

func TestA(t *testing.T) {
	_ = F(1)
}
`
		dir := module(t, map[string]string{
			"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": testABKillA,
		})
		cacheDir := filepath.Join(t.TempDir(), "cache")

		check := func(step, want, wantKiller string, wantReused, wantZeroProcs bool) {
			t.Helper()
			a := plainGoTestVerdict(t, dir, "", "p/p.go", "x == 0", "x != 0", nil, nil)
			bRes := run(t, dir, func(c *Config) { c.NoCache, c.CacheDir = true, t.TempDir() })
			cRes := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
			bm := find(t, bRes, "F", "EqualityOperator", "x != 0")
			cm := find(t, cRes, "F", "EqualityOperator", "x != 0")
			if a != want || bm.Status != want || cm.Status != want {
				t.Errorf("%s: A=%s B=%s C=%s, want all %s", step, a, bm.Status, cm.Status, want)
			}
			if wantKiller != "" && (!slices.Equal(bm.KilledBy, []string{wantKiller}) || !slices.Equal(cm.KilledBy, []string{wantKiller})) {
				t.Errorf("%s: killers B=%v C=%v, want [%s]", step, bm.KilledBy, cm.KilledBy, wantKiller)
			}
			wantCov := []string{"example.com/m/p#TestA", "example.com/m/p#TestB"}
			if !slices.Equal(bm.CoveredBy, wantCov) || !slices.Equal(cm.CoveredBy, wantCov) {
				t.Errorf("%s: CoveredBy B=%v C=%v, want %v (TestUnrelated excluded, TestA & TestB both kept)", step, bm.CoveredBy, cm.CoveredBy, wantCov)
			}
			if cm.Reused != wantReused {
				t.Errorf("%s: C reused=%v, want %v", step, cm.Reused, wantReused)
			}
			if wantZeroProcs && cRes.Processes != 0 {
				t.Errorf("%s: C processes=%d, want 0", step, cRes.Processes)
			}
		}

		check("initial_AB_A_kills", Killed, "example.com/m/p#TestA", false, false)
		check("unedited_AB_A_kills", Killed, "example.com/m/p#TestA", true, true)

		if err := os.WriteFile(filepath.Join(dir, "p/p_test.go"), []byte(testBAKillA), 0o644); err != nil {
			t.Fatal(err)
		}
		check("swapped_BA_A_kills", Killed, "example.com/m/p#TestA", true, false)

		if err := os.WriteFile(filepath.Join(dir, "p/p_test.go"), []byte(testBAKillB), 0o644); err != nil {
			t.Fatal(err)
		}
		check("only_B_kills_BA", Killed, "example.com/m/p#TestB", false, false)

		if err := os.WriteFile(filepath.Join(dir, "p/p_test.go"), []byte(testABKillB), 0o644); err != nil {
			t.Fatal(err)
		}
		check("only_B_kills_swapped_AB", Killed, "example.com/m/p#TestB", true, false)

		if err := os.WriteFile(filepath.Join(dir, "p/p_test.go"), []byte(testWeakAB), 0o644); err != nil {
			t.Fatal(err)
		}
		check("both_weak_AB", Survived, "", false, false)

		if err := os.WriteFile(filepath.Join(dir, "p/p_test.go"), []byte(testWeakBA), 0o644); err != nil {
			t.Fatal(err)
		}
		check("both_weak_swapped_BA", Survived, "", true, false)
	})

	checkForTestBridge := func(t *testing.T, workDir, modSubDir, bridgeFile string, patterns []string) {
		t.Helper()
		runDir := workDir
		if modSubDir != "" {
			runDir = filepath.Join(workDir, modSubDir)
		}
		cacheDir := filepath.Join(t.TempDir(), "cache")
		check := func(step, want string, wantReused, wantZeroProcs bool) {
			t.Helper()
			a := plainGoTestVerdict(t, workDir, modSubDir, "p/p.go", "x == 0", "x != 0", patterns, nil)
			bRes := run(t, runDir, func(c *Config) {
				c.NoCache, c.CacheDir = true, t.TempDir()
				c.Patterns = patterns
			})
			cRes := run(t, runDir, func(c *Config) {
				c.CacheDir = cacheDir
				c.Patterns = patterns
			})
			bm := find(t, bRes, "F", "EqualityOperator", "x != 0")
			cm := find(t, cRes, "F", "EqualityOperator", "x != 0")
			if a != want || bm.Status != want || cm.Status != want {
				t.Errorf("%s: A=%s B=%s C=%s, want all %s", step, a, bm.Status, cm.Status, want)
			}
			if cm.Reused != wantReused {
				t.Errorf("%s: C reused=%v, want %v", step, cm.Reused, wantReused)
			}
			if wantZeroProcs && cRes.Processes != 0 {
				t.Errorf("%s: C processes=%d, want 0", step, cRes.Processes)
			}
		}

		check("initial_true", Killed, false, false)
		check("unedited_true", Killed, true, true)

		edit(t, bridgeFile, "return true", "return false")
		check("edited_false", Survived, false, false)
		check("unedited_false", Survived, true, true)

		edit(t, bridgeFile, "return false", "return true")
		check("reverted_true", Killed, false, false)
	}

	writeTree := func(t *testing.T, root string, files map[string]string) {
		t.Helper()
		for rel, content := range files {
			p := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Run("external_test_only_vendor_bridge", func(t *testing.T) {
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"go.mod":             "module example.com/m\n\ngo 1.27\n\nrequire dep.example/bridge v0.1.0\n",
			"vendor/modules.txt": "# dep.example/bridge v0.1.0\n## explicit; go 1.27\ndep.example/bridge\n",
			"vendor/dep.example/bridge/bridge.go": `package bridge

import "example.com/m/p"

type M = p.Marker

func Ready() bool { return true }
`,
			"p/p.go":             "package p\n\ntype Marker struct{}\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/internal_test.go": "package p\n\nimport \"testing\"\n\nfunc TestInternal(t *testing.T) {}\n",
			"p/ext_test.go": `package p_test

import (
	"testing"

	"dep.example/bridge"
	"example.com/m/p"
)

func TestExternal(t *testing.T) {
	if p.F(1) && bridge.Ready() {
		t.Fatal("killed via ForTest vendor bridge")
	}
}
`,
		})
		checkForTestBridge(t, dir, "", filepath.Join(dir, "vendor/dep.example/bridge/bridge.go"), []string{"./..."})
	})

	// Review 21 #1a: same-module internal/bridge linked only as `internal/bridge [p.test]` under `./p`.
	t.Run("same_module_for_test_bridge_pattern_p", func(t *testing.T) {
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"go.mod": "module example.com/m\n\ngo 1.27\n",
			"internal/bridge/bridge.go": `package bridge

import "example.com/m/p"

type M = p.Marker

func Ready() bool { return true }
`,
			"p/p.go":             "package p\n\ntype Marker struct{}\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/internal_test.go": "package p\n\nimport \"testing\"\n\nfunc TestInternal(t *testing.T) {}\n",
			"p/ext_test.go": `package p_test

import (
	"testing"

	"example.com/m/internal/bridge"
	"example.com/m/p"
)

func TestExternal(t *testing.T) {
	if p.F(1) && bridge.Ready() {
		t.Fatal("killed via same-module ForTest bridge")
	}
}
`,
		})
		checkForTestBridge(t, dir, "", filepath.Join(dir, "internal/bridge/bridge.go"), []string{"./p"})
	})

	// Review 21 #1b: module-local testdata/bridge under default `./...` (ignored by `./...` pattern).
	t.Run("testdata_for_test_bridge", func(t *testing.T) {
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"go.mod": "module example.com/m\n\ngo 1.27\n",
			"testdata/bridge/bridge.go": `package bridge

import "example.com/m/p"

type M = p.Marker

func Ready() bool { return true }
`,
			"p/p.go":             "package p\n\ntype Marker struct{}\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/internal_test.go": "package p\n\nimport \"testing\"\n\nfunc TestInternal(t *testing.T) {}\n",
			"p/ext_test.go": `package p_test

import (
	"testing"

	"example.com/m/p"
	"example.com/m/testdata/bridge"
)

func TestExternal(t *testing.T) {
	if p.F(1) && bridge.Ready() {
		t.Fatal("killed via testdata ForTest bridge")
	}
}
`,
		})
		checkForTestBridge(t, dir, "", filepath.Join(dir, "testdata/bridge/bridge.go"), []string{"./..."})
	})

	// Review 21 #1c: go.work sibling module helper linked only as `sib/bridge [mod/p.test]` under `./...`.
	t.Run("gowork_sibling_for_test_bridge", func(t *testing.T) {
		ws := t.TempDir()
		writeTree(t, ws, map[string]string{
			"go.work":    "go 1.27\n\nuse (\n\t./mod\n\t./sib\n)\n",
			"mod/go.mod": "module example.com/mod\n\ngo 1.27\n",
			"sib/go.mod": "module example.com/sib\n\ngo 1.27\n",
			"sib/bridge/bridge.go": `package bridge

import "example.com/mod/p"

type M = p.Marker

func Ready() bool { return true }
`,
			"mod/p/p.go":             "package p\n\ntype Marker struct{}\n\nfunc F(x int) bool { return x == 0 }\n",
			"mod/p/internal_test.go": "package p\n\nimport \"testing\"\n\nfunc TestInternal(t *testing.T) {}\n",
			"mod/p/ext_test.go": `package p_test

import (
	"testing"

	"example.com/mod/p"
	"example.com/sib/bridge"
)

func TestExternal(t *testing.T) {
	if p.F(1) && bridge.Ready() {
		t.Fatal("killed via go.work sibling ForTest bridge")
	}
}
`,
		})
		checkForTestBridge(t, ws, "mod", filepath.Join(ws, "sib/bridge/bridge.go"), []string{"./..."})
	})

	// Review 21 #6 & #8: A, B, and C observe byte-for-byte identical GOFLAGS
	// (same exact overlay path), and the test compares the exact overlay path
	// even when an ancestor directory is named ".../outer-with-pathA/...".
	t.Run("explicit_worker_goflags_tmpdir_roundtrip", func(t *testing.T) {
		// Deliberately include "pathA" in the ancestor directory name (#8).
		root := filepath.Join(t.TempDir(), "outer-with-pathA")
		if runtime.GOOS == "windows" {
			cacheDir := filepath.Join(root, "cache 'with' spaces")
			absCache, err := filepath.Abs(cacheDir)
			if err != nil {
				t.Fatal(err)
			}
			expectedOv := filepath.Join(absCache, "overlay.json")
			ovFlag, ok := quoteGoFlag("-overlay=" + expectedOv)
			if !ok {
				t.Fatalf("unexpected unquoteable Windows path %q", expectedOv)
			}
			wantFlagsA := "-p=2 " + ovFlag
			dir := module(t, map[string]string{
				"p/p.go": "package p\n\nfunc F(x int) bool { return x == 0 }\n",
				"p/p_test.go": fmt.Sprintf(`package p

import (
	"os"
	"testing"
)

const wantFlags = %s

func TestGoFlags(t *testing.T) {
	if F(1) && os.Getenv("GOFLAGS") == wantFlags {
		t.Fatal("observed exact GOFLAGS A")
	}
}
`, strconv.Quote(wantFlagsA)),
			})
			checkWin := func(step, baseFlag, want string, wantReused, wantZeroProcs bool) {
				t.Helper()
				workerEnv := []string{"GOFLAGS=" + baseFlag}
				// Ensure expectedOv exists for A with empty Replace map while
				// preserving C's cacheDir around A and B.
				backup := filepath.Join(t.TempDir(), "win-backup")
				had := false
				if _, err := os.Stat(cacheDir); err == nil {
					had = true
					if err := os.Rename(cacheDir, backup); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.MkdirAll(absCache, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(expectedOv, []byte(`{"Replace":{}}`), 0o644); err != nil {
					t.Fatal(err)
				}
				a := plainGoTestVerdict(t, dir, "", "p/p.go", "x == 0", "x != 0", nil, []string{
					"GOFLAGS=" + baseFlag + " " + ovFlag,
				})
				_ = os.RemoveAll(cacheDir)
				if had {
					if err := os.Rename(backup, cacheDir); err != nil {
						t.Fatal(err)
					}
				}
				bRes := runWithSharedCacheDirNoCache(t, dir, cacheDir, func(c *Config) {
					c.WorkerEnv = workerEnv
				})
				cRes := run(t, dir, func(c *Config) {
					c.CacheDir = cacheDir
					c.WorkerEnv = workerEnv
				})
				bm := find(t, bRes, "F", "EqualityOperator", "x != 0")
				cm := find(t, cRes, "F", "EqualityOperator", "x != 0")
				if a != want || bm.Status != want || cm.Status != want {
					t.Errorf("%s: A=%s B=%s C=%s, want all %s", step, a, bm.Status, cm.Status, want)
				}
				if cm.Reused != wantReused {
					t.Errorf("%s: C reused=%v, want %v", step, cm.Reused, wantReused)
				}
				if wantZeroProcs && cRes.Processes != 0 {
					t.Errorf("%s: C processes=%d, want 0", step, cRes.Processes)
				}
			}
			checkWin("flagsA_initial", "-p=2", Killed, false, false)
			checkWin("flagsA_repeat", "-p=2", Killed, true, true)
			checkWin("flagsB_switched", "-p=4", Survived, false, false)
			checkWin("flagsB_repeat", "-p=4", Survived, true, true)
			checkWin("flagsA_roundtrip", "-p=2", Killed, false, false)
			return
		}

		pathA := filepath.Join(root, "pathA")
		pathB := filepath.Join(root, "pathB")
		workerTmp := filepath.Join(root, "workerFixed")
		for _, d := range []string{pathA, pathB, workerTmp} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cacheDir := filepath.Join(root, `cache 'with' "all"`)
		absCache, err := filepath.Abs(cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		overlayName := "gomutator-overlay-" + hashStrings(absCache) + ".json"
		wantOverlayA := filepath.Clean(filepath.Join(pathA, overlayName))

		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": fmt.Sprintf(`package p

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const wantOverlayA = %s

func parseOverlayFromGoFlags(t *testing.T, gf string) string {
	t.Helper()
	const prefix = "-p=2 "
	if !strings.HasPrefix(gf, prefix) {
		t.Fatalf("GOFLAGS=%%q missing prefix %%q", gf, prefix)
	}
	tok := gf[len(prefix):]
	if len(tok) >= 2 && ((tok[0] == '\'' && tok[len(tok)-1] == '\'') || (tok[0] == '"' && tok[len(tok)-1] == '"')) {
		tok = tok[1 : len(tok)-1]
	}
	ov, ok := strings.CutPrefix(tok, "-overlay=")
	if !ok {
		t.Fatalf("GOFLAGS=%%q token %%q missing -overlay=", gf, tok)
	}
	if !strings.HasPrefix(filepath.Base(ov), "gomutator-overlay-") {
		t.Fatalf("overlay basename %%q does not start with gomutator-overlay-", filepath.Base(ov))
	}
	return filepath.Clean(ov)
}

func TestGoFlags(t *testing.T) {
	ov := parseOverlayFromGoFlags(t, os.Getenv("GOFLAGS"))
	if F(1) && ov == wantOverlayA {
		t.Fatal("observed exact pathA overlay in GOFLAGS")
	}
}
`, strconv.Quote(wantOverlayA)),
		})
		workerEnv := []string{"TMPDIR=" + workerTmp, "GOFLAGS=-p=2"}

		check := func(step, parentTmp, want string, wantReused, wantZeroProcs bool) {
			t.Helper()
			t.Setenv("TMPDIR", parentTmp)
			// Write an empty overlay at the EXACT gomutator-overlay-<hash>.json
			// path in parentTmp so A, B, and C receive identical GOFLAGS (#6).
			expectedOv := filepath.Join(parentTmp, overlayName)
			if err := os.WriteFile(expectedOv, []byte(`{"Replace":{}}`), 0o644); err != nil {
				t.Fatal(err)
			}
			ovFlag, ok := quoteGoFlag("-overlay=" + expectedOv)
			if !ok {
				t.Fatalf("unexpected unquoteable temp overlay %q", expectedOv)
			}
			a := plainGoTestVerdict(t, dir, "", "p/p.go", "x == 0", "x != 0", nil, []string{
				"TMPDIR=" + workerTmp,
				"GOFLAGS=-p=2 " + ovFlag,
			})
			_ = os.Remove(expectedOv)

			bRes := runWithSharedCacheDirNoCache(t, dir, cacheDir, func(c *Config) {
				c.WorkerEnv = workerEnv
			})
			cRes := run(t, dir, func(c *Config) {
				c.CacheDir = cacheDir
				c.WorkerEnv = workerEnv
			})
			bm := find(t, bRes, "F", "EqualityOperator", "x != 0")
			cm := find(t, cRes, "F", "EqualityOperator", "x != 0")
			if a != want || bm.Status != want || cm.Status != want {
				t.Errorf("%s: A=%s B=%s C=%s, want all %s", step, a, bm.Status, cm.Status, want)
			}
			if cm.Reused != wantReused {
				t.Errorf("%s: C reused=%v, want %v", step, cm.Reused, wantReused)
			}
			if wantZeroProcs && cRes.Processes != 0 {
				t.Errorf("%s: C processes=%d, want 0", step, cRes.Processes)
			}
		}

		check("tmpA_initial", pathA, Killed, false, false)
		check("tmpA_repeat", pathA, Killed, true, true)
		check("tmpB_switched", pathB, Survived, false, false)
		check("tmpB_repeat", pathB, Survived, true, true)
		check("tmpA_roundtrip", pathA, Killed, false, false)
	})
}
