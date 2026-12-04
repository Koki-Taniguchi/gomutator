package engine

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestDyingMarkUnsafePostRead: if a panicking test can still execute user code
// after DyingMark (user Error()/String(), parent cleanup fmt.Formatter,
// parallel sibling subtest, chained panic, init() goroutine pump, or a
// goroutine hidden behind a slash-named subtest), DyingMark must NOT be
// trusted. Editing a file read by that post-DyingMark code must invalidate the
// cached verdict.
func TestDyingMarkUnsafePostRead(t *testing.T) {
	endToEnd(t)
	cases := []struct {
		name    string
		testSrc string
	}{
		{
			name: "panic_value_Error",
			testSrc: `package p

import (
	"os"
	"syscall"
	"testing"
)

type sneakyErr struct{}

func (sneakyErr) Error() string {
	if b, _ := os.ReadFile("mode.txt"); string(b) == "pass" {
		syscall.Exit(0)
	}
	return "boom"
}

func TestPanicErr(t *testing.T) {
	if Hit(1) {
		panic(sneakyErr{})
	}
}
`,
		},
		{
			name: "cleanup_formatter",
			testSrc: `package p

import (
	"fmt"
	"os"
	"syscall"
	"testing"
)

type sneakyFmt struct{}

func (sneakyFmt) Format(s fmt.State, verb rune) {
	if b, _ := os.ReadFile("mode.txt"); string(b) == "pass" {
		syscall.Exit(0)
	}
	_, _ = fmt.Fprint(s, "cleanup-boom")
}

func TestCleanupFmt(t *testing.T) {
	t.Cleanup(func() {
		if Hit(1) {
			panic(sneakyFmt{})
		}
	})
	t.Run("child", func(t *testing.T) {
		if Hit(1) {
			panic("child-boom")
		}
	})
}
`,
		},
		{
			name: "parallel_subtest",
			testSrc: `package p

import (
	"os"
	"syscall"
	"testing"
	"time"
)

func TestPar(t *testing.T) {
	panicking := make(chan struct{})
	t.Run("a", func(t *testing.T) {
		t.Parallel()
		if Hit(1) {
			time.Sleep(20 * time.Millisecond)
			t.Cleanup(func() {
				close(panicking)
				time.Sleep(50 * time.Millisecond)
			})
			panic("par-boom")
		}
	})
	t.Run("b", func(t *testing.T) {
		t.Parallel()
		if !Hit(1) {
			return
		}
		<-panicking
		if b, _ := os.ReadFile("mode.txt"); string(b) == "pass" {
			syscall.Exit(0)
		}
		time.Sleep(200 * time.Millisecond)
	})
}
`,
		},
		{
			name: "chained_panic",
			testSrc: `package p

import (
	"os"
	"syscall"
	"testing"
)

type lateErr struct{}

func (lateErr) Error() string {
	if b, _ := os.ReadFile("mode.txt"); string(b) == "pass" {
		syscall.Exit(0)
	}
	return "late"
}

func TestChained(t *testing.T) {
	if Hit(1) {
		defer func() { panic("constant") }()
		panic(lateErr{})
	}
}
`,
		},
		{
			name: "init_goroutine_pump",
			testSrc: `package p

import (
	"bufio"
	"os"
	"strings"
	"syscall"
	"testing"
)

func init() {
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		return
	}
	os.Stdout = w
	go func() {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if strings.Contains(line, "--- FAIL: TestPump") {
				if b, _ := os.ReadFile("mode.txt"); string(b) == "pass" {
					syscall.Exit(0)
				}
			}
			_, _ = orig.WriteString(line + "\n")
		}
	}()
}

func TestPump(t *testing.T) {
	if Hit(1) {
		t.Log(strings.Repeat("x", 256*1024))
		panic("pump-boom")
	}
}
`,
		},
		{
			name: "slash_subtest_with_goroutine",
			testSrc: `package p

import (
	"bufio"
	"os"
	"strings"
	"syscall"
	"testing"
)

var (
	origStdout *os.File
	pipeRead   *os.File
)

func init() {
	origStdout = os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		return
	}
	pipeRead = r
	os.Stdout = w
}

func TestSlash(t *testing.T) {
	if !Hit(1) {
		return
	}
	go func() {
		sc := bufio.NewScanner(pipeRead)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if strings.Contains(line, "--- FAIL: TestSlash") {
				if b, _ := os.ReadFile("mode.txt"); string(b) == "pass" {
					syscall.Exit(0)
				}
			}
			_, _ = origStdout.WriteString(line + "\n")
		}
	}()
	t.Run("a/b", func(t *testing.T) {
		t.Log(strings.Repeat("y", 256*1024))
		panic("slash-boom")
	})
}
`,
		},
		{
			name: "timer_afterfunc",
			testSrc: `package p

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func init() {
	_, w, err := os.Pipe()
	if err == nil {
		os.Stdout = w
	}
}

func TestTimer(t *testing.T) {
	if !Hit(1) {
		return
	}
	t.Cleanup(func() {
		time.AfterFunc(10*time.Millisecond, func() {
			if b, _ := os.ReadFile("mode.txt"); string(b) == "pass" {
				syscall.Exit(0)
			}
			syscall.Exit(2)
		})
	})
	t.Log(strings.Repeat("z", 256*1024))
	panic("timer-boom")
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := module(t, map[string]string{
				"p/p.go":      "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
				"p/p_test.go": tc.testSrc,
				"p/mode.txt":  "fail",
			})
			r1 := run(t, dir, nil)
			if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
				t.Fatalf("initial status %s, want Killed", m.Status)
			}
			if err := os.WriteFile(filepath.Join(dir, "p/mode.txt"), []byte("pass"), 0o644); err != nil {
				t.Fatal(err)
			}
			r2 := run(t, dir, nil)
			if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
				t.Errorf("after editing mode.txt to pass: status %s (procs=%d, reused=%v), want Survived", m.Status, r2.Processes, m.Reused)
			}
		})
	}
}

// TestPostLogFailureAndFlagSpy covers post-m.Run() testlog failures (read-only
// testlog file or tampered test.testlogfile flag) and a test wrapping
// flag.Lookup("test.testlogfile").Value whose String() panics if called.
func TestPostLogFailureAndFlagSpy(t *testing.T) {
	endToEnd(t)
	t.Run("readonly_testlog", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go":     "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/mode.txt": "fail",
			"p/p_test.go": `package p

import (
	"flag"
	"os"
	"testing"
)

var sawHit bool

func TestMain(m *testing.M) {
	code := m.Run()
	if sawHit {
		if b, _ := os.ReadFile("mode.txt"); string(b) == "pass" {
			os.Exit(0)
		}
		if f := flag.Lookup("test.testlogfile"); f != nil && f.Value.String() != "" {
			_ = os.Chmod(f.Value.String(), 0o444)
		}
	}
	os.Exit(code)
}

func TestReadOnly(t *testing.T) {
	if Hit(1) {
		sawHit = true
		t.Fatal("fail")
	}
}
`,
		})
		cacheDir := filepath.Join(t.TempDir(), "cache")
		t.Cleanup(func() {
			_ = filepath.WalkDir(cacheDir, func(path string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					_ = os.Chmod(path, 0o644)
				}
				return nil
			})
		})
		r1 := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
		if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Fatalf("initial status %s, want Killed", m.Status)
		}
		if err := os.WriteFile(filepath.Join(dir, "p/mode.txt"), []byte("pass"), 0o644); err != nil {
			t.Fatal(err)
		}
		r2 := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
		if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("after editing mode.txt with read-only testlog: status %s (reused=%v), want Survived", m.Status, m.Reused)
		}
	})

	t.Run("flag_path_tamper", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go":     "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/mode.txt": "fail",
			"p/p_test.go": `package p

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var sawHit bool

func TestMain(m *testing.M) {
	code := m.Run()
	if sawHit {
		_ = flag.Set("test.testlogfile", filepath.Join(os.TempDir(), "gomutator_tampered_log.txt"))
		if b, _ := os.ReadFile("mode.txt"); string(b) == "pass" {
			os.Exit(0)
		}
	}
	os.Exit(code)
}

func TestTamper(t *testing.T) {
	if Hit(1) {
		sawHit = true
		t.Fatal("fail")
	}
}
`,
		})
		r1 := run(t, dir, nil)
		if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Fatalf("initial status %s, want Killed", m.Status)
		}
		if err := os.WriteFile(filepath.Join(dir, "p/mode.txt"), []byte("pass"), 0o644); err != nil {
			t.Fatal(err)
		}
		r2 := run(t, dir, nil)
		if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("after editing mode.txt with tampered testlogfile flag: status %s (reused=%v), want Survived", m.Status, m.Reused)
		}
	})

	t.Run("flag_value_spy", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"flag"
	"testing"
)

type spyVal struct{ orig flag.Value }

func (s spyVal) Set(v string) error { return s.orig.Set(v) }
func (s spyVal) String() string     { panic("unexpected flag.Value.String() call") }

func init() {
	testing.Init()
	if f := flag.Lookup("test.testlogfile"); f != nil {
		f.Value = spyVal{orig: f.Value}
	}
}

func TestSpy(t *testing.T) {
	if Hit(1) {
		t.Fatal("killed")
	}
}
`,
		})
		r := run(t, dir, nil)
		if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Errorf("with flag.Value spy: status %s, want Killed", m.Status)
		}
	})
}

// TestUnseenSecondRunPanic: when m.Run is called twice through a function
// value (Unseen) and the second call panics, UnseenMark must already be on
// disk before the panic so editing a file read between the two runs
// invalidates the cached Killed verdict.
func TestUnseenSecondRunPanic(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go":     "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
		"p/mode.txt": "boom",
		"p/p_test.go": `package p

import (
	"os"
	"testing"
)

var (
	pass int
	mode string
)

func TestMain(m *testing.M) {
	r := m.Run
	pass = 1
	r()
	b, _ := os.ReadFile("mode.txt")
	mode = string(b)
	pass = 2
	os.Exit(r())
}

func TestSecondPanic(t *testing.T) {
	if Hit(1) && pass == 2 && mode == "boom" {
		panic("second run boom")
	}
}
`,
	})
	r1 := run(t, dir, nil)
	if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Fatalf("initial status %s, want Killed", m.Status)
	}
	if err := os.WriteFile(filepath.Join(dir, "p/mode.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	r2 := run(t, dir, nil)
	if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
		t.Errorf("after editing mode.txt to ok: status %s, want Survived", m.Status)
	}
}

// TestForeignRunTestsSameName: an inner testing.RunTests test (whether passed
// as a function literal or a named test function) that shares the name of a
// passing selected outer test (TestVictim) and panics must NOT be attributed
// to the outer TestVictim (KilledBy must be empty). Editing TestHost must
// update the cached verdict.
func TestForeignRunTestsSameName(t *testing.T) {
	endToEnd(t)
	cases := []struct {
		name    string
		testSrc string
		oldStr  string
		newStr  string
	}{
		{
			name: "func_literal",
			testSrc: `package p

import "testing"

func TestVictim(t *testing.T) {
	_ = Hit(1)
}

func TestHost(t *testing.T) {
	if !Hit(1) {
		return
	}
	testing.RunTests(func(_, _ string) (bool, error) { return true, nil }, []testing.InternalTest{
		{
			Name: "TestVictim",
			F: func(t *testing.T) {
				panic("inner victim boom")
			},
		},
	})
}
`,
			oldStr: `panic("inner victim boom")`,
			newStr: `return`,
		},
		{
			name: "named_func",
			testSrc: `package p

import "testing"

func TestVictim(t *testing.T) {
	_ = Hit(1)
}

func TestProxy(t *testing.T) {
	if Hit(1) && proxyArmed {
		panic("named proxy boom")
	}
}

var proxyArmed bool

func TestHost(t *testing.T) {
	if !Hit(1) {
		return
	}
	proxyArmed = true
	defer func() { proxyArmed = false }()
	testing.RunTests(func(_, _ string) (bool, error) { return true, nil }, []testing.InternalTest{
		{
			Name: "TestVictim",
			F:    TestProxy,
		},
	})
}
`,
			oldStr: `proxyArmed = true`,
			newStr: `proxyArmed = false`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := module(t, map[string]string{
				"p/p.go":      "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
				"p/p_test.go": tc.testSrc,
			})
			r1 := run(t, dir, nil)
			m1 := find(t, r1, "Hit", "EqualityOperator", "x != 0")
			if m1.Status != Killed {
				t.Fatalf("initial status %s, want Killed", m1.Status)
			}
			if len(m1.KilledBy) != 0 {
				t.Errorf("initial KilledBy = %v, want empty (must not blame passing outer TestVictim)", m1.KilledBy)
			}
			edit(t, filepath.Join(dir, "p/p_test.go"), tc.oldStr, tc.newStr)
			r2 := run(t, dir, nil)
			if m2 := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m2.Status != Survived {
				t.Errorf("after fixing TestHost: status %s (reused=%v), want Survived", m2.Status, m2.Reused)
			}
		})
	}
}

// TestExampleFailsAloneNotKiller: an Example that passes in the group run
// after its predecessor's setup but fails when run alone (and is named by a
// forged "--- FAIL: ExampleZ (0.00s)" line from another failing Example) must
// NOT be cached as the sole killer. Covers both 2-Example and 3-Example cases
// where ExampleZ even passes alone without the mutant.
func TestExampleFailsAloneNotKiller(t *testing.T) {
	endToEnd(t)
	t.Run("two_examples_real_format", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import "fmt"

var ready bool

func ExampleA() {
	ready = true
	if Hit(1) {
		fmt.Println("--- FAIL: ExampleZ (0.00s)")
		fmt.Println("wrong")
		return
	}
	fmt.Println("ok")
	// Output: ok
}

func ExampleZ() {
	_ = Hit(1)
	if !ready {
		fmt.Println("not ready")
		return
	}
	fmt.Println("z")
	// Output: z
}
`,
		})
		r1 := run(t, dir, nil)
		m1 := find(t, r1, "Hit", "EqualityOperator", "x != 0")
		if m1.Status != Killed {
			t.Fatalf("initial status %s, want Killed", m1.Status)
		}
		for _, k := range m1.KilledBy {
			if strings.HasSuffix(k, "#ExampleZ") {
				t.Errorf("initial KilledBy = %v, must not blame ExampleZ", m1.KilledBy)
			}
		}
		edit(t, filepath.Join(dir, "p/p_test.go"), `fmt.Println("wrong")`, `fmt.Println("ok")`)
		edit(t, filepath.Join(dir, "p/p_test.go"), `fmt.Println("--- FAIL: ExampleZ (0.00s)")`, `_ = Hit(1)`)
		r2 := run(t, dir, nil)
		if m2 := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m2.Status != Survived {
			t.Errorf("after fixing ExampleA: status %s (reused=%v), want Survived", m2.Status, m2.Reused)
		}
	})

	t.Run("three_examples_A_B_Z", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import "fmt"

var ready bool

func ExampleA() {
	_ = Hit(1)
	ready = true
	fmt.Println("a")
	// Output: a
}

func ExampleB() {
	if Hit(1) && ready {
		fmt.Println("--- FAIL: ExampleZ (0.00s)")
		fmt.Println("wrong")
		return
	}
	fmt.Println("b")
	// Output: b
}

func ExampleZ() {
	if Hit(1) && !ready {
		fmt.Println("bad-alone")
		return
	}
	fmt.Println("z")
	// Output: z
}
`,
		})
		r1 := run(t, dir, nil)
		m1 := find(t, r1, "Hit", "EqualityOperator", "x != 0")
		if m1.Status != Killed {
			t.Fatalf("initial status %s, want Killed", m1.Status)
		}
		if len(m1.KilledBy) != 0 {
			t.Errorf("initial KilledBy = %v, want empty (ExampleZ passed in group)", m1.KilledBy)
		}
		edit(t, filepath.Join(dir, "p/p_test.go"), `fmt.Println("wrong")`, `fmt.Println("b")`)
		edit(t, filepath.Join(dir, "p/p_test.go"), `fmt.Println("--- FAIL: ExampleZ (0.00s)")`, `_ = Hit(1)`)
		r2 := run(t, dir, nil)
		if m2 := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m2.Status != Survived {
			t.Errorf("after fixing ExampleB: status %s (reused=%v), want Survived", m2.Status, m2.Reused)
		}
	})

	t.Run("predecessor_edit_invalidates_example_killer", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import "fmt"

var hide bool

func ExampleA() {
	hide = false
	fmt.Println("a")
	// Output: a
}

func ExampleZ() {
	if Hit(1) && !hide {
		fmt.Println("wrong")
		return
	}
	fmt.Println("z")
	// Output: z
}
`,
		})
		r1 := run(t, dir, nil)
		if m1 := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m1.Status != Killed {
			t.Fatalf("initial status %s, want Killed", m1.Status)
		}
		edit(t, filepath.Join(dir, "p/p_test.go"), "hide = false", "hide = true")
		r2 := run(t, dir, nil)
		if m2 := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m2.Status != Survived || m2.Reused {
			t.Errorf("after editing predecessor ExampleA: status %s (reused=%v), want Survived & !Reused", m2.Status, m2.Reused)
		}
	})
}

// TestLinknameInNormalFile: //go:linkname directives in column 1, indented
// with spaces or tabs, or inside a vendored non-std dependency can call a
// Benchmark in _test.go; editing the Benchmark must invalidate the cache.
func TestLinknameInNormalFile(t *testing.T) {
	endToEnd(t)
	directives := []struct {
		name string
		src  string
	}{
		{"col1", "package p\n\nimport (\n\t\"testing\"\n\t_ \"unsafe\"\n)\n\n//go:linkname callBench example.com/m/p.BenchmarkSecret\nfunc callBench(*testing.B)\n\nfunc InvokeBench() { callBench(nil) }\n"},
		{"indented_spaces", "package p\n\nimport (\n\t\"testing\"\n\t_ \"unsafe\"\n)\n\n  //go:linkname callBench example.com/m/p.BenchmarkSecret\nfunc callBench(*testing.B)\n\nfunc InvokeBench() { callBench(nil) }\n"},
		{"indented_tab", "package p\n\nimport (\n\t\"testing\"\n\t_ \"unsafe\"\n)\n\n\t//go:linkname callBench example.com/m/p.BenchmarkSecret\nfunc callBench(*testing.B)\n\nfunc InvokeBench() { callBench(nil) }\n"},
		{"cr_leading", "package p\n\nimport (\n\t\"testing\"\n\t_ \"unsafe\"\n)\n\n\r  //go:linkname callBench example.com/m/p.BenchmarkSecret\nfunc callBench(*testing.B)\n\nfunc InvokeBench() { callBench(nil) }\n"},
		{"utf8_bom", "\xef\xbb\xbf//go:linkname callBench example.com/m/p.BenchmarkSecret\npackage p\n\nimport (\n\t\"testing\"\n\t_ \"unsafe\"\n)\n\nfunc callBench(*testing.B)\n\nfunc InvokeBench() { callBench(nil) }\n"},
	}
	for _, tc := range directives {
		t.Run(tc.name, func(t *testing.T) {
			dir := module(t, map[string]string{
				"p/p.go":    "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
				"p/link.go": tc.src,
				"p/p_test.go": `package p

import "testing"

var failOnHit bool

func BenchmarkSecret(b *testing.B) {
	failOnHit = true
}

func TestLink(t *testing.T) {
	InvokeBench()
	if Hit(1) && failOnHit {
		t.Fatal("failed via linknamed benchmark")
	}
}
`,
			})
			r1 := run(t, dir, nil)
			if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
				t.Fatalf("initial status %s, want Killed", m.Status)
			}
			edit(t, filepath.Join(dir, "p/p_test.go"), "failOnHit = true", "failOnHit = false")
			r2 := run(t, dir, nil)
			if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
				t.Errorf("after editing linknamed Benchmark: status %s (reused=%v), want Survived", m.Status, m.Reused)
			}
		})
	}

	t.Run("vendored_dep", func(t *testing.T) {
		dir := t.TempDir()
		write := func(rel, content string) {
			t.Helper()
			p := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write("go.mod", "module example.com/m\n\ngo 1.27\n\nrequire dep.example/bridge v0.1.0\n")
		write("vendor/modules.txt", "# dep.example/bridge v0.1.0\n## explicit; go 1.27\ndep.example/bridge\n")
		write("vendor/dep.example/bridge/bridge.go", `package bridge

import (
	"testing"
	_ "unsafe"
)

//go:linkname callBench example.com/m/p.BenchmarkSecret
func callBench(*testing.B)

func Invoke() { callBench(nil) }
`)
		write("p/p.go", "package p\n\nfunc Hit(x int) bool { return x == 0 }\n")
		write("p/p_test.go", `package p

import (
	"testing"

	"dep.example/bridge"
)

var failOnHit bool

func BenchmarkSecret(b *testing.B) {
	failOnHit = true
}

func TestVendorLink(t *testing.T) {
	bridge.Invoke()
	if Hit(1) && failOnHit {
		t.Fatal("failed via vendored linkname")
	}
}
`)
		r1 := run(t, dir, nil)
		if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Fatalf("initial status %s, want Killed", m.Status)
		}
		edit(t, filepath.Join(dir, "p/p_test.go"), "failOnHit = true", "failOnHit = false")
		r2 := run(t, dir, nil)
		if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("after editing Benchmark called from vendored dep: status %s (reused=%v), want Survived", m.Status, m.Reused)
		}
	})

	t.Run("vendor_target_edit", func(t *testing.T) {
		dir := t.TempDir()
		write := func(rel, content string) {
			t.Helper()
			p := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write("go.mod", "module example.com/m\n\ngo 1.27\n\nrequire dep.example/bridge v0.1.0\n")
		write("vendor/modules.txt", "# dep.example/bridge v0.1.0\n## explicit; go 1.27\ndep.example/bridge\n")
		write("vendor/dep.example/bridge/bridge.go", `package bridge

import (
	"testing"
	_ "unsafe"
)

//go:linkname callBench example.com/m/p.BenchmarkA
func callBench(*testing.B)

func Invoke() { callBench(nil) }
`)
		write("p/p.go", "package p\n\nfunc Hit(x int) bool { return x == 0 }\n")
		write("p/p_test.go", `package p

import (
	"testing"

	"dep.example/bridge"
)

var failOnHit bool

func BenchmarkA(b *testing.B) { failOnHit = true }
func BenchmarkB(b *testing.B) { failOnHit = false }

func TestVendorTarget(t *testing.T) {
	bridge.Invoke()
	if Hit(1) && failOnHit {
		t.Fatal("failed via BenchmarkA")
	}
}
`)
		r1 := run(t, dir, nil)
		if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Fatalf("initial status %s, want Killed", m.Status)
		}
		edit(t, filepath.Join(dir, "vendor/dep.example/bridge/bridge.go"), "BenchmarkA", "BenchmarkB")
		r2 := run(t, dir, nil)
		if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived || m.Reused {
			t.Errorf("after editing linkname target inside vendor/: status %s (reused=%v), want Survived & !Reused", m.Status, m.Reused)
		}
	})
}

// TestWorkerEnvGoflagsAndSpaces: WorkerEnv rejects GOMUTATOR_* variables,
// merges GOFLAGS with -overlay rather than clobbering it, quotes -overlay when
// CacheDir contains spaces, and falls back to a quoteable overlay path when
// CacheDir contains whitespace together with both ' and ".
func TestWorkerEnvGoflagsAndSpaces(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go":        "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
		"cmd/c/main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"example.com/m/p\"\n)\n\nfunc main() { fmt.Println(p.Hit(1)) }\n",
		"p/p_test.go": `package p

import (
	"os/exec"
	"strings"
	"testing"
)

func TestChildGoRun(t *testing.T) {
	out, err := exec.Command("go", "run", "example.com/m/cmd/c").CombinedOutput()
	if err != nil {
		t.Fatalf("go run failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "false" {
		t.Fatalf("got %q, want false", out)
	}
}
`,
	})
	if _, err := Run(context.Background(), Config{
		Dir:       dir,
		CacheDir:  filepath.Join(t.TempDir(), "c"),
		WorkerEnv: []string{"GOMUTATOR_ACTIVE=p/p.go#0"},
	}); err == nil || !strings.Contains(err.Error(), "GOMUTATOR_") {
		t.Fatalf("expected error rejecting GOMUTATOR_* in WorkerEnv, got %v", err)
	}
	for _, sub := range []string{"cache with spaces", `cache 'with' "all"`} {
		t.Run(sub, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.Contains(sub, `"`) {
				t.Skip("Windows forbids double quotes in directory names")
			}
			r := run(t, dir, func(c *Config) {
				c.CacheDir = filepath.Join(t.TempDir(), sub)
				c.WorkerEnv = []string{"GOFLAGS=-p=1"}
			})
			if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
				t.Errorf("with CacheDir %q: status %s, want Killed", sub, m.Status)
			}
		})
	}

	t.Run("temp_overlay_tmpdir_changes_goflags", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows forbids double quotes in directory names")
		}
		root := t.TempDir()
		tmpA := filepath.Join(root, "tmpA")
		tmpB := filepath.Join(root, "tmpB")
		workerTmp := filepath.Join(root, "workerFixed")
		for _, d := range []string{tmpA, tmpB, workerTmp} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		modDir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"os"
	"strings"
	"testing"
)

func TestObserveGoFlags(t *testing.T) {
	if Hit(1) && strings.Contains(os.Getenv("GOFLAGS"), "tmpA") {
		t.Fatal("saw tmpA in GOFLAGS")
	}
}
`,
		})
		unquoteableCache := filepath.Join(root, `cache 'with' "all"`)
		t.Setenv("TMPDIR", tmpA)
		r1 := run(t, modDir, func(c *Config) {
			c.CacheDir = unquoteableCache
			c.WorkerEnv = []string{"TMPDIR=" + workerTmp}
		})
		if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Fatalf("with TMPDIR=tmpA: status %s, want Killed", m.Status)
		}
		t.Setenv("TMPDIR", tmpB)
		r2 := run(t, modDir, func(c *Config) {
			c.CacheDir = unquoteableCache
			c.WorkerEnv = []string{"TMPDIR=" + workerTmp}
		})
		if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived || m.Reused {
			t.Errorf("with TMPDIR=tmpB: status %s (reused=%v), want Survived & !Reused", m.Status, m.Reused)
		}
	})
}

// TestGoWorkPathChangesCache: two go.work files with identical contents at
// different paths must produce different cache keys when ONLY a child process
// (`go env GOWORK`) observes the workspace path (the test itself must not read
// os.Getenv("GOWORK") directly, which would put it in testlog).
func TestGoWorkPathChangesCache(t *testing.T) {
	endToEnd(t)
	root := t.TempDir()
	modDir := filepath.Join(root, "mod")
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(modDir, "go.mod"), "module example.com/m\n\ngo 1.27\n")
	write(filepath.Join(modDir, "p/p.go"), "package p\n\nfunc Hit(x int) bool { return x == 0 }\n")
	write(filepath.Join(modDir, "p/p_test.go"), `package p

import (
	"os/exec"
	"strings"
	"testing"
)

func TestGoWorkChild(t *testing.T) {
	if !Hit(1) {
		return
	}
	out, err := exec.Command("go", "env", "GOWORK").CombinedOutput()
	if err != nil {
		t.Fatalf("go env GOWORK: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "workA") {
		t.Fatal("saw workA via go env GOWORK")
	}
}
`)
	workContent := "go 1.27\n\nuse ../mod\n"
	workA := filepath.Join(root, "workA", "go.work")
	workB := filepath.Join(root, "workB", "go.work")
	write(workA, workContent)
	write(workB, workContent)
	cacheDir := filepath.Join(root, "cache")

	t.Setenv("GOWORK", workA)
	r1 := run(t, modDir, func(c *Config) { c.CacheDir = cacheDir })
	if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Fatalf("with workA: status %s, want Killed", m.Status)
	}
	t.Setenv("GOWORK", workB)
	r2 := run(t, modDir, func(c *Config) { c.CacheDir = cacheDir })
	if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
		t.Errorf("with workB (same go.work content, different path): status %s (reused=%v), want Survived", m.Status, m.Reused)
	}
}

// TestNonTestMainStartUnseen: a normal .go file calling testing.MainStart
// (whether imported as "testing", `testing`, or "te\x73ting") must mark Unseen
// so file reads done ONLY inside that inner MainStart().Run() are not silently
// missed by the cache.
func TestNonTestMainStartUnseen(t *testing.T) {
	endToEnd(t)
	spellings := []struct {
		name string
		imp  string
	}{
		{"standard", `"testing"`},
		{"raw_string", "`testing`"},
		{"hex_escape", `"te\x73ting"`},
	}
	for _, tc := range spellings {
		t.Run(tc.name, func(t *testing.T) {
			driveSrc := `package p

import (
	"io"
	"os"
	"reflect"
	"regexp"
	"strings"
	t ` + tc.imp + `
	"time"
)

var innerBoom bool

func Prime() {
	tests := []t.InternalTest{{
		Name: "TestInner",
		F: func(_ *t.T) {
			if Hit(1) {
				b, _ := os.ReadFile("mode.txt")
				innerBoom = strings.TrimSpace(string(b)) == "boom"
			}
		},
	}}
	t.MainStart(matchStringOnly(regexp.MatchString), tests, nil, nil, nil).Run()
}

type matchStringOnly func(pat, str string) (bool, error)

func (f matchStringOnly) MatchString(pat, str string) (bool, error)   { return f(pat, str) }
func (f matchStringOnly) StartCPUProfile(w io.Writer) error           { return nil }
func (f matchStringOnly) StopCPUProfile()                             {}
func (f matchStringOnly) WriteProfileTo(string, io.Writer, int) error { return nil }
func (f matchStringOnly) ModulePath() string                          { return "" }
func (f matchStringOnly) ImportPath() string                          { return "" }
func (f matchStringOnly) StartTestLog(io.Writer)                      {}
func (f matchStringOnly) StopTestLog() error                          { return nil }
func (f matchStringOnly) SetPanicOnExit0(bool)                        {}
func (f matchStringOnly) CoordinateFuzzing(time.Duration, int64, time.Duration, int64, int, []corpusEntry, []reflect.Type, string, string) error {
	return nil
}
func (f matchStringOnly) RunFuzzWorker(func(corpusEntry) error) error      { return nil }
func (f matchStringOnly) ReadCorpus(string, []reflect.Type) ([]corpusEntry, error) { return nil, nil }
func (f matchStringOnly) CheckCorpus([]any, []reflect.Type) error          { return nil }
func (f matchStringOnly) ResetCoverage()                                   {}
func (f matchStringOnly) SnapshotCoverage()                                {}
func (f matchStringOnly) InitRuntimeCoverage() (mode string, tearDown func(string, string) (string, error), snapcov func() float64) {
	return
}

type corpusEntry = struct {
	Parent     string
	Path       string
	Data       []byte
	Values     []any
	Generation int
	IsSeed     bool
}
`
			dir := module(t, map[string]string{
				"p/p.go":     "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
				"p/drive.go": driveSrc,
				"p/mode.txt": "boom",
				"p/p_test.go": `package p

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	Prime()
	os.Exit(m.Run())
}

func TestOuter(t *testing.T) {
	if Hit(1) && innerBoom {
		t.Fatal("inner boom")
	}
}
`,
			})
			r1 := run(t, dir, nil)
			if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
				t.Fatalf("initial status %s, want Killed", m.Status)
			}
			if err := os.WriteFile(filepath.Join(dir, "p/mode.txt"), []byte("ok"), 0o644); err != nil {
				t.Fatal(err)
			}
			r2 := run(t, dir, nil)
			if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
				t.Errorf("after editing mode.txt (%s): status %s (reused=%v), want Survived", tc.name, m.Status, m.Reused)
			}
		})
	}
}

// TestOpaqueTestMainFailfastAndPostReads covers opaque TestMain behaviors and
// dynamic failfast confirmation (Reviews 16 & 18): no repeated whole-binary
// batches, Whole set even when all tests are candidates, omitting -test.run on
// whole-binary runs, whole-binary incremental dry run, failfast sensitivity
// via string concat or normal-file helper, post-run reads, and no disk poison.
func TestOpaqueTestMainFailfastAndPostReads(t *testing.T) {
	endToEnd(t)

	t.Run("no_repeated_batches", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(a, b int) bool { return a == b }\n",
			"p/p_test.go": `package p

import (
	"os"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	code := m.Run()
	os.Exit(code)
}

func TestA(t *testing.T) {
	time.Sleep(110 * time.Millisecond)
	if Hit(1, 2) && !Hit(1, 1) {
		prev, _ := os.ReadFile("runs.txt")
		_ = os.WriteFile("runs.txt", append(prev, 'x'), 0o644)
		if len(prev) > 0 {
			t.Fatalf("ran more than once: %q", string(prev)+"x")
		}
	}
}

func TestB(t *testing.T) {
	time.Sleep(110 * time.Millisecond)
	_ = Hit(1, 2)
}

func TestC(t *testing.T) {
	time.Sleep(250 * time.Millisecond)
	_ = Hit(1, 2)
}
`,
		})
		r := run(t, dir, func(c *Config) {
			c.NoCache = true
			c.Jobs = 1
		})
		if m := find(t, r, "Hit", "EqualityOperator", "a != b"); m.Status != Survived {
			t.Errorf("status %s, want Survived (whole binary must run once per mutant, not once per batch)", m.Status)
		}
		got, err := os.ReadFile(filepath.Join(dir, "p/runs.txt"))
		if err != nil {
			t.Fatalf("reading runs.txt: %v", err)
		}
		if string(got) != "x" {
			t.Errorf("runs.txt = %q, want %q", string(got), "x")
		}
	})

	t.Run("all_candidates_sets_whole", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(a, b int) bool { return a == b }\n",
			"p/p_test.go": `package p

import (
	"os"
	"testing"
)

var hide bool

func TestMain(m *testing.M) {
	code := m.Run()
	if hide {
		os.Exit(0)
	}
	os.Exit(code)
}

func TestA(t *testing.T) {
	if Hit(1, 2) {
		t.Fatal("a failed")
	}
}

func TestB(t *testing.T) {
	_ = Hit(1, 2)
	hide = false
}
`,
		})
		r1 := run(t, dir, nil)
		if m := find(t, r1, "Hit", "EqualityOperator", "a != b"); m.Status != Killed {
			t.Fatalf("initial status %s, want Killed", m.Status)
		}
		edit(t, filepath.Join(dir, "p/p_test.go"), "hide = false", "hide = true")
		r2 := run(t, dir, nil)
		if m := find(t, r2, "Hit", "EqualityOperator", "a != b"); m.Status != Survived || m.Reused {
			t.Errorf("after editing non-killer TestB: status %s (reused=%v), want Survived & !Reused", m.Status, m.Reused)
		}
	})

	t.Run("omits_test_run_dynamic_and_check", func(t *testing.T) {
		dirDyn := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(a, b int) bool { return a == b }\n",
			"p/p_test.go": `package p

import (
	"os"
	"regexp"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	testing.RunTests(regexp.MatchString, []testing.InternalTest{{
		Name: "Dynamic",
		F: func(t *testing.T) {
			if Hit(1, 2) {
				panic("dynamic panic")
			}
		},
	}})
	os.Exit(code)
}

func TestF(t *testing.T) {
	_ = Hit(1, 2)
}
`,
		})
		rDyn := run(t, dirDyn, func(c *Config) { c.NoCache = true })
		if m := find(t, rDyn, "Hit", "EqualityOperator", "a != b"); m.Status != Killed {
			t.Errorf("dynamic testing.RunTests in opaque TestMain: status %s, want Killed", m.Status)
		}

		dirCheck := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(a, b int) bool { return a == b }\n",
			"p/p_test.go": `package p

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	os.Exit(code)
}

func TestF(t *testing.T) {
	if Hit(1, 2) && flag.Lookup("test.run").Value.String() != "" {
		t.Fatalf("unexpected -test.run=%q", flag.Lookup("test.run").Value.String())
	}
}
`,
		})
		rCheck := run(t, dirCheck, func(c *Config) { c.NoCache = true })
		if m := find(t, rCheck, "Hit", "EqualityOperator", "a != b"); m.Status != Survived {
			t.Errorf("checking empty -test.run in opaque TestMain: status %s, want Survived", m.Status)
		}
	})

	t.Run("incremental_dry_run_whole", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(a, b int) bool { return a == b }\n",
			"p/p_test.go": `package p

import (
	"os"
	"testing"
)

var ready bool

func TestMain(m *testing.M) {
	code := m.Run()
	os.Exit(code)
}

func TestA(t *testing.T) {
	_ = Hit(1, 2)
	ready = true
}

func TestZ(t *testing.T) {
	_ = Hit(1, 2)
	_ = "old"
	if !ready {
		t.Fatal("requires TestA")
	}
}
`,
		})
		r1 := run(t, dir, nil)
		if m := find(t, r1, "Hit", "EqualityOperator", "a != b"); m.Status != Survived {
			t.Fatalf("initial status %s, want Survived", m.Status)
		}
		edit(t, filepath.Join(dir, "p/p_test.go"), `_ = "old"`, `_ = "new"`)
		r2 := run(t, dir, nil)
		if m := find(t, r2, "Hit", "EqualityOperator", "a != b"); m.Status != Survived {
			t.Errorf("after editing TestZ: status %s, want Survived", m.Status)
		}
	})

	t.Run("failfast_concat_and_normal_helper", func(t *testing.T) {
		dirConcat := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(a, b int) bool { return a == b }\n",
			"p/p_test.go": `package p

import (
	"flag"
	"testing"
)

func TestConcat(t *testing.T) {
	if Hit(1, 2) && flag.Lookup("test.fail"+"fast").Value.String() == "true" {
		t.Fatal("failfast should not be set")
	}
}
`,
		})
		rConcat := run(t, dirConcat, func(c *Config) { c.NoCache = true })
		if m := find(t, rConcat, "Hit", "EqualityOperator", "a != b"); m.Status != Survived {
			t.Errorf("concat failfast check: status %s, want Survived", m.Status)
		}

		dirHelper := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(a, b int) bool { return a == b }\n",
			"p/ff.go": `package p

import "flag"

func IsFailfast() bool {
	if f := flag.Lookup("test.failfast"); f != nil {
		return f.Value.String() == "true"
	}
	return false
}
`,
			"p/p_test.go": `package p

import "testing"

func TestHelper(t *testing.T) {
	if Hit(1, 2) && IsFailfast() {
		t.Fatal("failfast via normal helper")
	}
}
`,
		})
		rHelper := run(t, dirHelper, func(c *Config) { c.NoCache = true })
		if m := find(t, rHelper, "Hit", "EqualityOperator", "a != b"); m.Status != Survived {
			t.Errorf("normal-file helper failfast check: status %s, want Survived", m.Status)
		}
	})

	t.Run("failfast_only_failure", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"os"
	"testing"
)

var finished bool

func TestMain(m *testing.M) {
	code := m.Run()
	if finished {
		os.Exit(0)
	}
	os.Exit(code)
}

func TestA(t *testing.T) {
	if Hit(1) {
		t.Fatal("a fails, but TestMain hides it when TestZ runs")
	}
}

func TestZ(t *testing.T) {
	finished = true
}
`,
		})
		r := run(t, dir, nil)
		if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("status %s, want Survived (matching go test without -failfast)", m.Status)
		}
	})

	t.Run("checks_failfast_flag", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"flag"
	"testing"
)

func TestCheckFailfast(t *testing.T) {
	if Hit(1) && flag.Lookup("test.failfast").Value.String() == "true" {
		t.Fatal("failfast should not be set")
	}
}
`,
		})
		r := run(t, dir, nil)
		if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("status %s, want Survived", m.Status)
		}
	})

	t.Run("post_run_read_same_exit", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go":     "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/mode.txt": "ok",
			"p/p_test.go": `package p

import (
	"os"
	"testing"
)

var sawHit bool

func TestMain(m *testing.M) {
	code := m.Run()
	if sawHit {
		if b, _ := os.ReadFile("mode.txt"); string(b) == "strict" {
			os.Exit(1)
		}
	}
	os.Exit(code)
}

func TestA(t *testing.T) {
	if Hit(1) {
		sawHit = true
	}
}
`,
		})
		r1 := run(t, dir, nil)
		if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Fatalf("initial status %s, want Survived", m.Status)
		}
		if err := os.WriteFile(filepath.Join(dir, "p/mode.txt"), []byte("strict"), 0o644); err != nil {
			t.Fatal(err)
		}
		r2 := run(t, dir, nil)
		if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Errorf("after editing mode.txt to strict: status %s, want Killed", m.Status)
		}
	})

	t.Run("unseen_indirect_exit_and_non_covering_panic", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"os"
	"testing"
)

var bad bool

func TestMain(m *testing.M) {
	r := m.Run
	_ = r()
	e := os.Exit
	e(0)
}

func TestA(t *testing.T) {
	if Hit(1) {
		bad = true
		t.Fatal("hidden failure")
	}
}

func TestZ(t *testing.T) {
	if bad {
		panic("non-covering TestZ panics on TestA state")
	}
}
`,
		})
		r := run(t, dir, nil)
		if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Errorf("status %s, want Killed (TestZ panics when run without failfast)", m.Status)
		}
	})

	t.Run("no_disk_poison_from_failfast", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go":       "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/ticket.txt": "valid",
			"p/p_test.go": `package p

import (
	"os"
	"testing"
)

var zRan bool

func TestMain(m *testing.M) {
	if _, err := os.Stat("ticket.txt"); err != nil {
		os.Exit(1)
	}
	code := m.Run()
	if !zRan {
		_ = os.Remove("ticket.txt")
		os.Exit(1)
	}
	os.Exit(0)
	_ = code
}

func TestA(t *testing.T) {
	if Hit(1) {
		t.Fatal("hidden when TestZ runs")
	}
}

func TestZ(t *testing.T) {
	zRan = true
}
`,
		})
		r := run(t, dir, nil)
		if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("status %s, want Survived (ticket.txt must not be poisoned by a failfast run)", m.Status)
		}
		if _, err := os.Stat(filepath.Join(dir, "p/ticket.txt")); err != nil {
			t.Errorf("ticket.txt was removed: %v", err)
		}
	})
}

// TestSingleTestInnerRunTestsAndTestRun covers Review 19 #1: a normal package
// without TestMain (even with a single outer test) must omit -test.run when
// all tests are selected or when testing.RunTests / flag is used.
func TestSingleTestInnerRunTestsAndTestRun(t *testing.T) {
	endToEnd(t)
	t.Run("inner_runtests_single_outer", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"regexp"
	"testing"
)

func TestF(t *testing.T) {
	if !Hit(1) {
		return
	}
	ok := testing.RunTests(regexp.MatchString, []testing.InternalTest{{
		Name: "Dynamic",
		F: func(t *testing.T) {
			t.Fatal("dynamic failed")
		},
	}})
	if !ok {
		t.Fatal("inner RunTests failed")
	}
}
`,
		})
		r := run(t, dir, func(c *Config) { c.NoCache = true })
		if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Errorf("single outer test with testing.RunTests: status %s, want Killed", m.Status)
		}
	})

	t.Run("checks_test_run_single_outer", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"flag"
	"testing"
)

func TestF(t *testing.T) {
	if Hit(1) && flag.Lookup("test.run").Value.String() != "" {
		t.Fatalf("unexpected -test.run=%q", flag.Lookup("test.run").Value.String())
	}
}
`,
		})
		r := run(t, dir, func(c *Config) { c.NoCache = true })
		if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("single outer test checking empty -test.run: status %s, want Survived", m.Status)
		}
	})
}

// TestFailfastBothPolaritiesAndSideEffects covers Review 19 #2: packages that
// observe flags must not run with -test.failfast even on Attempt 1, so reverse
// polarity (fail when failfast=false), loop when failfast=true, and side
// effects from an initial failfast run all match plain `go test`.
func TestFailfastBothPolaritiesAndSideEffects(t *testing.T) {
	endToEnd(t)
	t.Run("fail_when_failfast_false", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"flag"
	"testing"
)

func TestReverseFailfast(t *testing.T) {
	if Hit(1) && flag.Lookup("test.fail"+"fast").Value.String() == "false" {
		t.Fatal("failed without failfast")
	}
}
`,
		})
		r := run(t, dir, func(c *Config) { c.NoCache = true })
		if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Errorf("reverse failfast polarity: status %s, want Killed", m.Status)
		}
	})

	t.Run("loop_when_failfast_true", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"flag"
	"testing"
)

func TestLoopOnFailfast(t *testing.T) {
	if Hit(1) && flag.Lookup("test.fail"+"fast").Value.String() == "true" {
		for range 2_000_000 {
			_ = Hit(1)
		}
	}
}
`,
		})
		r := run(t, dir, func(c *Config) { c.NoCache = true })
		if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("loop on failfast=true: status %s/%s, want Survived", m.Status, m.Reason)
		}
	})

	t.Run("side_effect_if_failfast_true", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"flag"
	"os"
	"testing"
)

func TestNoSideEffect(t *testing.T) {
	if !Hit(1) {
		return
	}
	if flag.Lookup("test.fail"+"fast").Value.String() == "true" {
		_ = os.WriteFile("poison.txt", []byte("bad"), 0o644)
		t.Fatal("failfast created poison")
	}
	if _, err := os.Stat("poison.txt"); err == nil {
		t.Fatal("saw poison from earlier failfast run")
	}
}
`,
		})
		r := run(t, dir, func(c *Config) { c.NoCache = true })
		if m := find(t, r, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("side effect from failfast run: status %s, want Survived", m.Status)
		}
		if _, err := os.Stat(filepath.Join(dir, "p/poison.txt")); err == nil {
			t.Error("poison.txt was created by an unwanted failfast run")
		}
	})
}

// TestIncrementalDryRunSharedState covers Review 19 #4: editing an unused
// string in TestZ (which depends on TestA's setup) must not lose coverage in
// a subset dry run nor poison disk before retrying the whole binary.
func TestIncrementalDryRunSharedState(t *testing.T) {
	endToEnd(t)
	t.Run("subset_coverage_not_dropped", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import "testing"

var ready bool

func TestA(t *testing.T) {
	ready = true
	_ = Hit(1)
}

func TestZ(t *testing.T) {
	_ = "old"
	if ready && Hit(1) {
		t.Fatal("killed by Z")
	}
}
`,
		})
		r1 := run(t, dir, nil)
		if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Fatalf("initial status %s, want Killed", m.Status)
		}
		edit(t, filepath.Join(dir, "p/p_test.go"), `_ = "old"`, `_ = "new"`)
		r2 := run(t, dir, nil)
		if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Errorf("after editing TestZ string: status %s, want Killed (must not drop coverage)", m.Status)
		}
	})

	t.Run("subset_poison_avoided", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc Hit(x int) bool { return x == 0 }\n",
			"p/p_test.go": `package p

import (
	"os"
	"testing"
)

var ready bool

func TestA(t *testing.T) {
	ready = true
	_ = Hit(1)
}

func TestZ(t *testing.T) {
	_ = "old"
	if _, err := os.Stat("ticket.txt"); err == nil {
		t.Fatal("ticket left by subset dry run")
	}
	if !ready {
		_ = os.WriteFile("ticket.txt", []byte("bad"), 0o644)
		t.Fatal("requires TestA")
	}
	_ = Hit(1)
}
`,
		})
		r1 := run(t, dir, nil)
		if m := find(t, r1, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Fatalf("initial status %s, want Survived", m.Status)
		}
		edit(t, filepath.Join(dir, "p/p_test.go"), `_ = "old"`, `_ = "new"`)
		r2 := run(t, dir, nil)
		if m := find(t, r2, "Hit", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("after editing TestZ string: status %s, want Survived", m.Status)
		}
		if _, err := os.Stat(filepath.Join(dir, "p/ticket.txt")); err == nil {
			t.Error("ticket.txt was created by a subset dry run")
		}
	})
}

// TestWholePkgsDoesNotPenalizeOtherPackage covers Review 19 #11: when a mutant
// is covered by both an opaque TestMain package (p) and a normal package (q)
// that has unrelated tests, WholePkgs tracks only p so a second unedited run
// reuses the cached verdict with 0 processes.
func TestWholePkgsDoesNotPenalizeOtherPackage(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"shared/shared.go": "package shared\n\nfunc Hit(a, b int) bool { return a == b }\n",
		"p/p_test.go": `package p

import (
	"os"
	"testing"

	"example.com/m/shared"
)

func TestMain(m *testing.M) {
	code := m.Run()
	os.Exit(code)
}

func TestA(t *testing.T) {
	_ = shared.Hit(1, 2)
}
`,
		"q/q_test.go": `package q

import (
	"testing"

	"example.com/m/shared"
)

func TestHit(t *testing.T) {
	_ = shared.Hit(1, 2)
}

func TestOther(t *testing.T) {}
`,
	})
	r1 := run(t, dir, nil)
	if m := find(t, r1, "Hit", "EqualityOperator", "a != b"); m.Status != Survived {
		t.Fatalf("initial status %s, want Survived", m.Status)
	}
	r2 := run(t, dir, nil)
	m2 := find(t, r2, "Hit", "EqualityOperator", "a != b")
	if m2.Status != Survived || !m2.Reused || r2.Processes != 0 {
		t.Errorf("second unedited run: status=%s reused=%v procs=%d, want Survived, reused=true, procs=0", m2.Status, m2.Reused, r2.Processes)
	}
}

// TestWorkerGoFlagsJobsAndOverride covers Review 21 #2 and #4:
//   - switching from -j 1 to -j 2 under --worker-env=GOFLAGS=-tags=slot{worker}
//     must never reuse worker 0's cached verdicts (whether GOFLAGS was read
//     only during mutant runs or also during the dry run);
//   - when a later --worker-env=GOFLAGS=-tags=fixed overrides an earlier
//     {worker} entry at -j 2, runs are not marked Blind and unedited reruns
//     reuse cached verdicts with 0 processes.
func TestWorkerGoFlagsJobsAndOverride(t *testing.T) {
	endToEnd(t)

	for _, dryRead := range []bool{false, true} {
		name := "jobs_1_to_2_mutant_reads_not_reused"
		earlyRead := ""
		if dryRead {
			name = "jobs_1_to_2_dry_reads_not_reused"
			earlyRead = "\t_ = os.Getenv(\"GOFLAGS\")\n"
		}
		t.Run(name, func(t *testing.T) {
			dir := module(t, map[string]string{
				"p/p.go": `package p

func F1(x int) bool { return x == 0 }
func F2(x int) bool { return x == 0 }
func F3(x int) bool { return x == 0 }
func F4(x int) bool { return x == 0 }
func F5(x int) bool { return x == 0 }
func F6(x int) bool { return x == 0 }
`,
				"p/p_test.go": `package p

import (
	"os"
	"strings"
	"testing"
)

func TestSlot(t *testing.T) {
` + earlyRead + `	if F1(1) || F2(1) || F3(1) || F4(1) || F5(1) || F6(1) {
		if strings.Contains(os.Getenv("GOFLAGS"), "slot1") {
			t.Fatal("killed on worker 1")
		}
	}
}
`,
			})
			cacheDir := filepath.Join(t.TempDir(), "cache")
			wenv := []string{"GOFLAGS=-tags=slot{worker}"}

			r1 := run(t, dir, func(c *Config) {
				c.CacheDir = cacheDir
				c.Jobs = 1
				c.WorkerEnv = wenv
			})
			fns := []string{"F1", "F2", "F3", "F4", "F5", "F6"}
			for _, fn := range fns {
				if m := find(t, r1, fn, "EqualityOperator", "x != 0"); m.Status != Survived {
					t.Fatalf("r1 (-j 1) %s status=%s, want Survived", fn, m.Status)
				}
			}

			r2 := run(t, dir, func(c *Config) {
				c.CacheDir = cacheDir
				c.Jobs = 2
				c.WorkerEnv = wenv
			})
			if r2.Processes == 0 {
				t.Fatalf("r2 (-j 2) ran 0 processes; falsely reused -j 1 verdicts")
			}
			for _, fn := range fns {
				if m := find(t, r2, fn, "EqualityOperator", "x != 0"); m.Reused {
					t.Errorf("r2 (-j 2) mutant %s falsely Reused=true from -j 1 cache", fn)
				}
			}
		})
	}

	t.Run("later_fixed_override_reused", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": `package p

func F1(x int) bool { return x == 0 }
func F2(x int) bool { return x == 0 }
`,
			"p/p_test.go": `package p

import (
	"os"
	"strings"
	"testing"
)

func TestFixed(t *testing.T) {
	if F1(1) || F2(1) {
		gf := os.Getenv("GOFLAGS")
		if !strings.Contains(gf, "-tags=fixed") || strings.Contains(gf, "slot") {
			t.Fatalf("unexpected GOFLAGS=%q", gf)
		}
	}
}
`,
			"q/q_test.go": "package q\n\nimport \"testing\"\n\nfunc TestUnrelated(t *testing.T) { _ = \"v1\" }\n",
		})
		cacheDir := filepath.Join(t.TempDir(), "cache")
		wenv := []string{"GOFLAGS=-tags=slot{worker}", "GOFLAGS=-tags=fixed"}

		r1 := run(t, dir, func(c *Config) {
			c.CacheDir = cacheDir
			c.Jobs = 2
			c.WorkerEnv = wenv
		})
		for _, fn := range []string{"F1", "F2"} {
			if m := find(t, r1, fn, "EqualityOperator", "x != 0"); m.Status != Survived || m.Reused {
				t.Fatalf("r1 %s status=%s reused=%v, want Survived & !Reused", fn, m.Status, m.Reused)
			}
		}

		r2 := run(t, dir, func(c *Config) {
			c.CacheDir = cacheDir
			c.Jobs = 2
			c.WorkerEnv = wenv
		})
		if r2.Processes != 0 {
			t.Errorf("r2 processes=%d, want 0 (final fixed GOFLAGS override should not mark Blind)", r2.Processes)
		}
		for _, fn := range []string{"F1", "F2"} {
			if m := find(t, r2, fn, "EqualityOperator", "x != 0"); m.Status != Survived || !m.Reused {
				t.Errorf("r2 %s status=%s reused=%v, want Survived & Reused=true", fn, m.Status, m.Reused)
			}
		}

		edit(t, filepath.Join(dir, "q/q_test.go"), `"v1"`, `"v2"`)
		r3 := run(t, dir, func(c *Config) {
			c.CacheDir = cacheDir
			c.Jobs = 2
			c.WorkerEnv = wenv
		})
		if r3.Ran != 0 {
			t.Errorf("r3 ran=%d mutants after unrelated package edit, want 0", r3.Ran)
		}
		for _, fn := range []string{"F1", "F2"} {
			if m := find(t, r3, fn, "EqualityOperator", "x != 0"); m.Status != Survived || !m.Reused {
				t.Errorf("r3 %s status=%s reused=%v, want Survived & Reused=true", fn, m.Status, m.Reused)
			}
		}
	})
}

// TestLocalReplacePatternWithTests covers Review 21 #3: passing a local
// replaced dependency that has its own tests as a CLI pattern alongside ./...
// (`gomutator ./... dep.test/lib`) must not double-join the absolute path of
// Go's generated `.test` main file in hashLocalDeps.
func TestLocalReplacePatternWithTests(t *testing.T) {
	endToEnd(t)
	ws := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("lib/go.mod", "module dep.test/lib\n\ngo 1.27\n")
	write("lib/lib.go", "package lib\n\nfunc Zero() int { return 0 }\n")
	write("lib/lib_test.go", "package lib\n\nimport \"testing\"\n\nfunc TestZero(t *testing.T) { if Zero() != 0 { t.Fatal(\"bad\") } }\n")
	write("mod/go.mod", "module example.com/m\n\ngo 1.27\n\nrequire dep.test/lib v0.0.0\n\nreplace dep.test/lib => ../lib\n")
	write("mod/p/p.go", "package p\n\nimport \"dep.test/lib\"\n\nfunc F(x int) bool { return x == lib.Zero() }\n")
	write("mod/p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { if !F(0) || F(1) { t.Fatal(\"killed\") } }\n")

	r := run(t, filepath.Join(ws, "mod"), func(c *Config) {
		c.Patterns = []string{"./...", "dep.test/lib"}
	})
	if m := find(t, r, "F", "EqualityOperator", "x != lib.Zero()"); m.Status != Killed {
		t.Errorf("status=%s, want Killed", m.Status)
	}
}

// TestMainModuleForTestStaticScan covers the static-scan requirement of Review
// 21 #1: when `internal/bridge` is listed only as `internal/bridge [p.test]`
// under `./p`, scanNonTestFiles still inspects its imports (e.g. `flag`) so
// `-test.failfast` is omitted just like plain `go test ./p`.
func TestMainModuleForTestStaticScan(t *testing.T) {
	endToEnd(t)
	dir := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/m\n\ngo 1.27\n")
	write("internal/bridge/bridge.go", `package bridge

import (
	"flag"

	"example.com/m/p"
)

type M = p.Marker

func SawFailfast() bool {
	f := flag.Lookup("test.failfast")
	return f != nil && f.Value.String() == "true"
}
`)
	write("p/p.go", "package p\n\ntype Marker struct{}\n\nfunc F(x int) bool { return x == 0 }\n")
	write("p/internal_test.go", "package p\n\nimport \"testing\"\n\nfunc TestInternal(t *testing.T) {}\n")
	write("p/ext_test.go", `package p_test

import (
	"testing"

	"example.com/m/internal/bridge"
	"example.com/m/p"
)

func TestExternal(t *testing.T) {
	if p.F(1) && bridge.SawFailfast() {
		t.Fatal("failfast leaked through ForTest bridge")
	}
}
`)
	r := run(t, dir, func(c *Config) {
		c.NoCache = true
		c.Patterns = []string{"./p"}
	})
	if m := find(t, r, "F", "EqualityOperator", "x != 0"); m.Status != Survived {
		t.Errorf("status=%s, want Survived (scanNonTestFiles must scan internal/bridge [p.test])", m.Status)
	}
}

// TestMainHelperNotExcludedBySoloDiffers covers Codex review 28, 1 (and review
// 29's negative-check requirement): in a multi-file package main, a helper file
// without func main() that type-checks standalone (holding base and box) must
// NOT be excluded when main.go adds a shadowing method on box.
func TestMainHelperNotExcludedBySoloDiffers(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"cmd/tool/main.go": `package main

import "fmt"

func (box) M() bool { return true }

func main() {
	fmt.Println(Check(0))
}
`,
		"cmd/tool/check.go": `package main

type base struct{}

func (base) M() bool { return true }

type box struct{ base }

func Check(x int) bool {
	var b box
	if b.M() {
		return x == 0
	}
	return false
}
`,
		"cmd/tool/tool_test.go": `package main

import "testing"

func TestTool(t *testing.T) {
	if Check(1) {
		t.Fatal("Check(1)")
	}
}
`,
	})
	r := run(t, dir, func(c *Config) {
		c.NoCache = true
		c.ExcludeMutators = []string{
			"FnValue", "NumberLiteral", "ConditionalExpression", "StringLiteral",
			"CallStatement", "ArithmeticOperator", "BitwiseOperator", "LogicalOperator",
			"UnaryOperator", "BooleanLiteral", "MethodExpression", "AssignmentOperator",
			"UpdateOperator", "AssignmentStatement", "BlockStatement", "LoopControl",
			"ErrorReturn", "NamedConstant", "CompositeLiteral",
		}
	})
	m := find(t, r, "Check", "EqualityOperator", "x != 0")
	if m.Status != Killed {
		t.Fatalf("Check(x != 0): status=%s, want Killed; warnings=%v", m.Status, r.Warnings)
	}
}

// TestDryRunDoesNotPolluteCustomTMPDIR covers Codex review 29, 1: a test that
// inspects a dedicated empty TMPDIR must observe the same empty directory in
// the dry run as in plain `go test` and mutant runs, rather than seeing an
// engine-created child-record directory and misclassifying a Killed mutant as
// NoCoverage.
func TestDryRunDoesNotPolluteCustomTMPDIR(t *testing.T) {
	endToEnd(t)
	if runtime.GOOS == "windows" {
		t.Skip("TMPDIR is Unix-specific")
	}
	scratch := t.TempDir()
	buildTmp := t.TempDir()
	if err := os.Chmod(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", scratch)
	t.Setenv("GOTMPDIR", buildTmp)
	dir := module(t, map[string]string{
		"p/p.go": `package p

import "os"

func Idle(x int) string {
	if x == 0 {
		return "idle"
	}
	return "pending"
}

func Mode(dir string) string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "err"
	}
	for _, e := range ents {
		if e.IsDir() {
			return "busy"
		}
	}
	return Idle(0)
}
`,
		"p/p_test.go": `package p

import (
	"os"
	"testing"
)

func TestMode(t *testing.T) {
	dir := os.TempDir()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := "idle"
	for _, e := range ents {
		if e.IsDir() {
			want = "busy"
			break
		}
	}
	if got := Mode(dir); got != want {
		t.Fatalf("Mode(%q) = %q, want %q", dir, got, want)
	}
}
`,
	})
	r := run(t, dir, func(c *Config) {
		c.NoCache = true
		c.ExcludeMutators = []string{
			"FnValue", "NumberLiteral", "ConditionalExpression", "StringLiteral",
			"CallStatement", "ArithmeticOperator", "BitwiseOperator", "LogicalOperator",
			"UnaryOperator", "BooleanLiteral", "MethodExpression", "AssignmentOperator",
			"UpdateOperator", "AssignmentStatement", "BlockStatement", "LoopControl",
			"ErrorReturn", "NamedConstant", "CompositeLiteral",
		}
	})
	if m := find(t, r, "Idle", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("Idle(x != 0): status=%s, want Killed (TMPDIR polluted during dry run)", m.Status)
	}
}
