package engine

import (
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

// copyFixture copies the tree at src into the directory dst, which exists,
// as the tests of src see it: a link stays a link (to a file or to a
// directory, with the target as written), and files and directories keep
// their permission bits. .gomutator (a cache) is left out. A file of another
// kind (a FIFO, a socket) is an error: a copy that is a regular file would
// make the fixture another one.
func copyFixture(src, dst string) error {
	type dirMode struct {
		path string
		perm fs.FileMode
	}
	var dirs []dirMode
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if d.Name() == ".gomutator" && rel != "." {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(target, to)
		case info.IsDir():
			if rel != "." {
				// Writable while it is filled: its bits are set at the end.
				if err := os.Mkdir(to, 0o755); err != nil {
					return err
				}
			}
			dirs = append(dirs, dirMode{to, info.Mode().Perm()})
			return nil
		case info.Mode().IsRegular():
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(to, b, 0o600); err != nil {
				return err
			}
			return os.Chmod(to, info.Mode().Perm()) // not what the umask leaves
		default:
			return fmt.Errorf("%s: a file of kind %v is not copied", path, info.Mode().Type())
		}
	})
	if err != nil {
		return err
	}
	for _, d := range slices.Backward(dirs) { // a directory after what is in it
		if err := os.Chmod(d.path, d.perm); err != nil {
			return err
		}
	}
	return nil
}

// removeFixture removes a copy made by copyFixture, whose directories need
// not be writable.
func removeFixture(dir string) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	_ = os.RemoveAll(dir)
}

// errPlainBuild is evalPlainGoTest's error for a hand-applied mutation that
// does not compile.
var errPlainBuild = errors.New("plain go test failed to build")

// evalPlainGoTest decides the mutation oldSub -> newSub of mutFile as a
// developer would by hand: on an independent copy of workDir (copyFixture;
// in modSubDir of it if non-empty) it runs `go test -count=1` on the
// patterns, as go test starts the binaries (no -json and no -v: either one
// changes testing.Verbose() and how the binaries are started), and takes
// the exit status alone: 0 is Survived, even if a TestMain hid a failure.
// The unmutated copy must pass first. A failure is Killed only if every test
// binary of the patterns still compiles (go test -c, package by package);
// one that does not compile is errPlainBuild, never a detection.
func evalPlainGoTest(workDir, modSubDir, mutFile, oldSub, newSub string, patterns, extraEnv []string) (string, error) {
	handDir, err := os.MkdirTemp("", "gomutator-plain-*")
	if err != nil {
		return "", err
	}
	defer removeFixture(handDir)
	binDir, err := os.MkdirTemp("", "gomutator-plain-bin-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(binDir) }()
	if err := copyFixture(workDir, handDir); err != nil {
		return "", err
	}

	runDir := handDir
	if modSubDir != "" {
		runDir = filepath.Join(handDir, modSubDir)
	}
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	// goCmd runs go in the copy; failed reports a run that ended with a
	// status other than 0, err one that did not run.
	goCmd := func(args ...string) (out string, failed bool, err error) {
		cmd := exec.Command("go", args...)
		cmd.Dir = runDir
		cmd.Env = withPWD(append(os.Environ(), extraEnv...), runDir)
		b, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(b), true, nil
		}
		return string(b), false, err
	}
	test := append([]string{"test", "-count=1"}, patterns...)

	out, failed, err := goCmd(test...)
	if err != nil {
		return "", err
	}
	if failed {
		return "", fmt.Errorf("baseline did not pass:\n%s", out)
	}

	target := filepath.Join(runDir, mutFile)
	info, err := os.Stat(target)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(target)
	if err != nil {
		return "", err
	}
	s := string(b)
	if n := strings.Count(s, oldSub); n != 1 {
		return "", fmt.Errorf("%s contains %q %d times, want 1", mutFile, oldSub, n)
	}
	// Written in place, with the file's bits as they were after it.
	if err := os.Chmod(target, info.Mode().Perm()|0o200); err != nil {
		return "", err
	}
	if err := os.WriteFile(target, []byte(strings.Replace(s, oldSub, newSub, 1)), 0o600); err != nil {
		return "", err
	}
	if err := os.Chmod(target, info.Mode().Perm()); err != nil {
		return "", err
	}

	out, failed, err = goCmd(test...)
	if err != nil {
		return "", err
	}
	if !failed {
		return Survived, nil
	}
	listCmd := exec.Command("go", append([]string{"list"}, patterns...)...)
	listCmd.Dir = runDir
	listCmd.Env = withPWD(append(os.Environ(), extraEnv...), runDir)
	listOut, err := listCmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("%w: go list:\n%s%s", errPlainBuild, listOut, exit.Stderr)
		}
		return "", err
	}
	for i, pkg := range strings.Fields(string(listOut)) {
		// One at a time: go test -c refuses two packages whose paths end
		// alike (one test binary name).
		bin := filepath.Join(binDir, strconv.Itoa(i)+".test")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		if cout, cfailed, err := goCmd("test", "-c", "-o", bin, pkg); err != nil {
			return "", err
		} else if cfailed {
			return "", fmt.Errorf("%w:\n%s\n%s", errPlainBuild, out, cout)
		}
	}
	return Killed, nil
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
	if !errors.Is(err, errPlainBuild) {
		t.Fatalf("evalPlainGoTest returned (%q, %v) for a compile error, want errPlainBuild", v, err)
	}
}

// TestPlainGoTestOracleMatchesNativeRun covers Review 22 #4: evalPlainGoTest
// must decide as go test -count=1 does on the fixture itself, with the
// mutation written into it. Each case first decides that way (raw: the exit
// status, and go vet for whether the packages still compile), then asks the
// helper about the restored fixture. The cases are the ones the earlier
// helper got wrong (it ran go test -json, which makes testing.Verbose() true
// and read a TestMain's hidden failure from the events, and it copied every
// file as a regular one of mode 0644), and the ones it got right.
func TestPlainGoTestOracleMatchesNativeRun(t *testing.T) {
	endToEnd(t)
	const buildError = "build-error"
	const orig = "package p\n\nfunc F(x int) bool { return x == 0 }\n"
	testFile := func(body, more string) string {
		return "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nvar _ = os.Args\n\nfunc TestF(t *testing.T) {\n" + body + "\n}\n" + more
	}
	detect := testFile("\tif F(1) {\n\t\tt.Fatal(\"detect\")\n\t}", "")
	for _, tc := range []struct {
		name  string
		files map[string]string
		to    string                         // the replacement of x == 0
		setup func(t *testing.T, dir string) // after the files are written
		posix bool                           // permission bits and links as on Unix
		want  string
	}{
		{name: "verbose_returns_early", want: Killed, files: map[string]string{
			"x_test.go": testFile("\tif testing.Verbose() {\n\t\treturn\n\t}\n\tif F(1) {\n\t\tt.Fatal(\"detect\")\n\t}", ""),
		}},
		{name: "testmain_hides_failure", want: Survived, files: map[string]string{
			"x_test.go": testFile("\tif F(1) {\n\t\tt.Fatal(\"hidden\")\n\t}", "\nfunc TestMain(m *testing.M) {\n\t_ = m.Run()\n\tos.Exit(0)\n}\n"),
		}},
		{name: "executable_bit", want: Killed, posix: true, files: map[string]string{
			"x_test.go":     testFile("\tif F(1) {\n\t\ts, err := os.Stat(\"testdata/tool\")\n\t\tif err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n\t\tif s.Mode().Perm()&0o111 != 0 {\n\t\t\tt.Fatal(\"executable\")\n\t\t}\n\t}", ""),
			"testdata/tool": "fixture\n",
		}, setup: func(t *testing.T, dir string) {
			if err := os.Chmod(filepath.Join(dir, "testdata/tool"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "read_only_source", want: Killed, posix: true, files: map[string]string{
			"x_test.go": testFile("\tif F(1) {\n\t\ts, err := os.Stat(\"x.go\")\n\t\tif err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n\t\tif s.Mode().Perm()&0o222 == 0 {\n\t\t\tt.Fatal(\"read-only\")\n\t\t}\n\t}", ""),
		}, setup: func(t *testing.T, dir string) {
			if err := os.Chmod(filepath.Join(dir, "x.go"), 0o444); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "read_only_directory", want: Killed, posix: true, files: map[string]string{
			"x_test.go":        testFile("\tif F(1) {\n\t\ts, err := os.Stat(\"testdata/ro\")\n\t\tif err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n\t\tif s.Mode().Perm()&0o222 == 0 {\n\t\t\tt.Fatal(\"read-only\")\n\t\t}\n\t}", ""),
			"testdata/ro/file": "fixture\n",
		}, setup: func(t *testing.T, dir string) {
			ro := filepath.Join(dir, "testdata/ro")
			if err := os.Chmod(ro, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(ro, 0o755) }) // for t.TempDir's removal
		}},
		{name: "link_to_file", want: Killed, posix: true, files: map[string]string{
			"x_test.go":     testFile("\tif F(1) {\n\t\ts, err := os.Lstat(\"testdata/current\")\n\t\tif err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n\t\tif s.Mode()&os.ModeSymlink != 0 {\n\t\t\tt.Fatal(\"link\")\n\t\t}\n\t}", ""),
			"testdata/tool": "fixture\n",
		}, setup: func(t *testing.T, dir string) {
			if err := os.Symlink("tool", filepath.Join(dir, "testdata/current")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "link_to_directory", want: Killed, posix: true, files: map[string]string{
			"x_test.go":          testFile("\tif F(1) {\n\t\ts, err := os.Lstat(\"testdata/current\")\n\t\tif err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n\t\tif _, err := os.Stat(\"testdata/current/file\"); err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n\t\tif s.Mode()&os.ModeSymlink != 0 {\n\t\t\tt.Fatal(\"link\")\n\t\t}\n\t}", ""),
			"testdata/real/file": "fixture\n",
		}, setup: func(t *testing.T, dir string) {
			if err := os.Symlink("real", filepath.Join(dir, "testdata/current")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "compile_error", want: buildError, to: "unknownFunction()", files: map[string]string{"x_test.go": detect}},
		{name: "test_fails", want: Killed, files: map[string]string{"x_test.go": detect}},
		{name: "example", want: Killed, files: map[string]string{
			"x_test.go": "package p\n\nimport \"fmt\"\n\nfunc ExampleF() {\n\tfmt.Println(F(1))\n\t// Output: false\n}\n",
		}},
		{name: "two_packages", want: Killed, files: map[string]string{
			"x_test.go":         detect,
			"two/other.go":      "package two\n",
			"two/other_test.go": "package two\n\nimport \"testing\"\n\nfunc TestOther(t *testing.T) {}\n",
		}},
		// go test -c refuses two packages whose paths end alike at once
		// (one test binary name): a compile check that builds the patterns
		// together would call this a build error.
		{name: "two_packages_of_one_binary_name", want: Killed, files: map[string]string{
			"x_test.go":       detect,
			"one/q/q.go":      "package q\n",
			"one/q/q_test.go": "package q\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {}\n",
			"two/q/q.go":      "package q\n",
			"two/q/q_test.go": "package q\n\nimport \"testing\"\n\nfunc TestTwo(t *testing.T) {}\n",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.posix && runtime.GOOS == "windows" {
				t.Skip("permission bits and links as on Unix")
			}
			t.Setenv("GOWORK", "off")
			dir := t.TempDir()
			files := map[string]string{"go.mod": "module example.org/oracle\n\ngo 1.27\n", "x.go": orig}
			for name, src := range tc.files {
				files[name] = src
			}
			for name, src := range files {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.setup != nil {
				tc.setup(t, dir)
			}
			to := tc.to
			if to == "" {
				to = "x != 0"
			}
			goCmd := func(args ...string) (string, error) {
				cmd := exec.Command("go", args...)
				cmd.Dir = dir
				cmd.Env = withPWD(os.Environ(), dir)
				b, err := cmd.CombinedOutput()
				return string(b), err
			}
			// write replaces x.go's source and leaves its bits as they are.
			source := filepath.Join(dir, "x.go")
			info, err := os.Stat(source)
			if err != nil {
				t.Fatal(err)
			}
			write := func(src string) {
				t.Helper()
				if err := os.Chmod(source, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(source, []byte(src), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(source, info.Mode().Perm()); err != nil {
					t.Fatal(err)
				}
			}
			if out, err := goCmd("test", "-count=1", "./..."); err != nil {
				t.Fatalf("the fixture does not pass: %v\n%s", err, out)
			}
			write(strings.Replace(orig, "x == 0", to, 1))
			raw := Survived
			if _, err := goCmd("test", "-count=1", "./..."); err != nil {
				raw = Killed
				if _, err := goCmd("vet", "./..."); err != nil {
					raw = buildError
				}
			}
			write(orig)
			if raw != tc.want {
				t.Fatalf("go test on the fixture itself: %s, want %s", raw, tc.want)
			}

			got, err := evalPlainGoTest(dir, "", "x.go", "x == 0", to, []string{"./..."}, nil)
			if errors.Is(err, errPlainBuild) {
				got, err = buildError, nil
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != raw {
				t.Errorf("evalPlainGoTest: %s, go test on the fixture itself: %s", got, raw)
			}
		})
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
//   - A: plain `go test -count=1` on an independently hand-mutated copy (evalPlainGoTest)
//   - B: gomutator with --no-cache
//   - C: gomutator reusing a persistent CacheDir across edits
func TestThreeWayEquivalence(t *testing.T) {
	endToEnd(t)

	t.Run("independent_two_tests_order_swap", func(t *testing.T) {
		testABKillA := `package p

import "testing"

func TestUnrelated(t *testing.T) { ran(unrelatedMark) }

func TestA(t *testing.T) {
	ran(aMark)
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

func TestUnrelated(t *testing.T) { ran(unrelatedMark) }

func TestB(t *testing.T) {
	_ = F(0)
}

func TestA(t *testing.T) {
	ran(aMark)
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

func TestUnrelated(t *testing.T) { ran(unrelatedMark) }

func TestB(t *testing.T) {
	if !F(0) {
		t.Fatal("B detects mutant")
	}
}

func TestA(t *testing.T) {
	ran(aMark)
	_ = F(1)
}
`
		testABKillB := `package p

import "testing"

func TestUnrelated(t *testing.T) { ran(unrelatedMark) }

func TestA(t *testing.T) {
	ran(aMark)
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

func TestUnrelated(t *testing.T) { ran(unrelatedMark) }

func TestA(t *testing.T) {
	ran(aMark)
	_ = F(1)
}

func TestB(t *testing.T) {
	_ = F(0)
}
`
		testWeakBA := `package p

import "testing"

func TestUnrelated(t *testing.T) { ran(unrelatedMark) }

func TestB(t *testing.T) {
	_ = F(0)
}

func TestA(t *testing.T) {
	ran(aMark)
	_ = F(1)
}
`
		// Review 22 #7: that TestUnrelated is not among CoveredBy does not
		// show that the runs of a mutant left it out (CoveredBy is the dry
		// run's). The tests mark, in files outside the module, that they
		// ran with a mutant active: through syscall, which testing's log
		// of what the tests read does not see.
		marks := t.TempDir()
		aMark, unrelatedMark := filepath.Join(marks, "a"), filepath.Join(marks, "unrelated")
		dir := module(t, map[string]string{
			"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": testABKillA,
			"p/marks_test.go": fmt.Sprintf(`package p

import "syscall"

const (
	aMark         = %s
	unrelatedMark = %s
)

// ran adds a byte to the file at path in a run the engine makes for a mutant
// (not its dry run, nor go test).
func ran(path string) {
	if v, ok := syscall.Getenv("GOMUTATOR_ACTIVE"); !ok || v == "" {
		return
	}
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_APPEND, 0o644)
	if err != nil {
		panic(err)
	}
	if _, err := syscall.Write(fd, []byte("x")); err != nil {
		panic(err)
	}
	_ = syscall.Close(fd)
}
`, strconv.Quote(aMark), strconv.Quote(unrelatedMark)),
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

		// TestA, which reaches the mutants, shows that the marks work.
		if b, err := os.ReadFile(aMark); err != nil || len(b) == 0 {
			t.Errorf("TestA left no mark in the runs of the mutants (%v): the marks do not show what ran", err)
		}
		if b, err := os.ReadFile(unrelatedMark); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("TestUnrelated, which reaches no mutant, ran %d times with one active (%v)", len(b), err)
		}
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
	// Review 22 #6: A's copy and B and C each find the go.work of their own
	// tree (GOWORK=auto), whatever go test's environment names: off, or
	// another workspace's file.
	t.Run("gowork_sibling_for_test_bridge", func(t *testing.T) {
		t.Setenv("GOWORK", "auto")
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
	//
	// Review 22 #7: with mutantOnly, the test reads GOFLAGS only once F(1)
	// holds, which it does under the mutant alone: the dry run reads nothing,
	// and only what the mutant's own run read (its test log) tells the reuse
	// that the parent's TMPDIR, and so the overlay's path, changed.
	goFlagsRoundtrip := func(t *testing.T, mutantOnly bool) {
		// Deliberately include "pathA" in the ancestor directory name (#8).
		root := filepath.Join(t.TempDir(), "outer-with-pathA")
		if runtime.GOOS == "windows" {
			if mutantOnly {
				t.Skip("the overlay's path does not follow the parent's temporary directory on Windows")
			}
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
		readGoFlags := "ov := parseOverlayFromGoFlags(t, os.Getenv(\"GOFLAGS\"))\n\tif F(1) && ov == wantOverlayA {"
		if mutantOnly {
			readGoFlags = "if F(1) && parseOverlayFromGoFlags(t, os.Getenv(\"GOFLAGS\")) == wantOverlayA {"
		}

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
	%s
		t.Fatal("observed exact pathA overlay in GOFLAGS")
	}
}
`, strconv.Quote(wantOverlayA), readGoFlags),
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
	}
	t.Run("explicit_worker_goflags_tmpdir_roundtrip", func(t *testing.T) { goFlagsRoundtrip(t, false) })
	t.Run("explicit_worker_goflags_read_by_the_mutant_only", func(t *testing.T) { goFlagsRoundtrip(t, true) })
}
