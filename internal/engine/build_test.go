package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestBinaryName: as go test -c names it, on Windows with .exe.
func TestBinaryName(t *testing.T) {
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	for ip, want := range map[string]string{"m/a": "a.test", "m/a/v2": "a.test", "v2": "v2.test"} {
		if got := binaryName(ip); got != want+exe {
			t.Errorf("%s: %s, want %s", ip, got, want+exe)
		}
	}
}

func TestBatches(t *testing.T) {
	for _, c := range []struct {
		pkgs []string
		want string
	}{
		{nil, "[]"},
		{[]string{"m/a", "m/b"}, "[[m/a m/b]]"},
		{[]string{"m/x/util", "m/util", "m/y/util", "m/z", "m/v2", "x/m"}, "[[m/x/util m/z m/v2] [m/util x/m] [m/y/util]]"},
		{[]string{"m/a/v2", "m/a", "m/b/v2"}, "[[m/a/v2 m/b/v2] [m/a]]"},
	} {
		if got := fmt.Sprint(batches(c.pkgs)); got != c.want {
			t.Errorf("%v: %s, want %s", c.pkgs, got, c.want)
		}
	}
}

func TestCompileErrors(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "module with spaces")
	cache := filepath.Join(root, ".gomutator")
	e := &engine{root: root, cache: cache}
	got := e.compileErrors(fmt.Sprintf(`# example.com/m/p [example.com/m/p.test]
p/p.go:3:14: undefined: x
	continued on another line
	%s:12:2: cannot use y (variable of type int) as string value
%s:7:1: missing return
./s.go:1:9: syntax error
./.gomutator/overlay/lib/l.go:10:8: bad operand
.up/p.go:1:2: outside the overlay
%s:2:3: not in the module
note: module requires Go 1.27
p/p_test.go:x:1: no position
`, filepath.Join(cache, "overlay", "q", "q.go"), filepath.Join(root, "r", "r.go"), filepath.Join(base, "elsewhere", "x.go")))
	want := []errorAt{
		{"p/p.go", 3, 14, "undefined: x"},
		{"q/q.go", 12, 2, "cannot use y (variable of type int) as string value"},
		{"r/r.go", 7, 1, "missing return"},
		{"s.go", 1, 9, "syntax error"},
		{"lib/l.go", 10, 8, "bad operand"},
		{".up/p.go", 1, 2, "outside the overlay"},
		{"../elsewhere/x.go", 2, 3, "not in the module"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("errors %v", got)
	}
	e.cache = root + "-cache"
	// Only the overlay encodes ".." as ".up". A source directory
	// with that name must keep it, even next to a shortened path.
	got = e.compileErrors(`.-cache/overlay/p/p.go:2:3: missing return
.-cache/other/p.go:4:5: undefined: y
.up/p.go:1:2: outside the overlay
`)
	want = []errorAt{
		{"p/p.go", 2, 3, "missing return"},
		{".-cache/other/p.go", 4, 5, "undefined: y"},
		{".up/p.go", 1, 2, "outside the overlay"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("shortened sibling cache: %v", got)
	}
}

func TestFailedBuildOutput(t *testing.T) {
	got, err := failedBuildOutput([]byte(`
{"Action":"build-output","ImportPath":"p [p.test]","Output":"p.go:3:"}
{"Action":"build-output","ImportPath":"p","Output":"p.go:4:6: can inline F\n"}
{"Action":"build-output","ImportPath":"q","Output":"q.go:1:1: another error\n"}
{"Action":"build-output","ImportPath":"p [p.test]","Output":"2: bad value\n"}
{"Action":"build-fail","ImportPath":"p [p.test]"}
{"Action":"fail","Package":"p","Output":"FAIL\n"}
{"Action":"build-fail","ImportPath":"q"}
{"Action":"build-fail","ImportPath":"q"}
`))
	if err != nil || got != "p.go:3:2: bad value\nq.go:1:1: another error\n" {
		t.Errorf("failed output %q, %v", got, err)
	}
	if _, err := failedBuildOutput([]byte("truncated")); err == nil {
		t.Error("accepted invalid build events")
	}
}

// A compiler's JSON stream and an early go command error on stderr
// are separate. An incomplete stream matters only if the build failed.
func TestBuildOutput(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.mustRun(nil)
	pkgs := []string{fakeModPath + "/calc"}
	e := f.e
	e.goRun = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		_, stderr, err := f.goRun(ctx, args...)
		return []byte("{"), stderr, err
	}
	if _, err := e.build(t.Context(), pkgs); err != nil {
		t.Errorf("successful build: %v", err)
	}
	f.buildFails = "go: build interrupted"
	_, err := e.build(t.Context(), pkgs)
	if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), f.buildFails) {
		t.Errorf("incomplete output: %v", err)
	}
	e.goRun = func(context.Context, ...string) ([]byte, []byte, error) {
		return []byte(`{"Action":"build-output","ImportPath":"p","Output":"link failed\n"}
{"Action":"build-fail","ImportPath":"p"}`), []byte("go: stopped"), errors.New("exit status 1")
	}
	if _, err := e.build(t.Context(), pkgs); err == nil || !strings.Contains(err.Error(), "link failed\ngo: stopped") {
		t.Errorf("failure outside a mutation site: %v", err)
	}

	// Even a position inside a real site on stderr is not a build event.
	e.goRun = f.goRun
	f.compileError = "Add ArithmeticOperator a - b"
	f.buildFails, _ = f.rejected()
	before := len(f.ran("build"))
	_, err = e.build(t.Context(), pkgs)
	if f.buildFails == "" || err == nil || !strings.Contains(err.Error(), f.buildFails) ||
		len(f.ran("build")) != before+1 || len(e.next.CompileErrors) != 0 {
		t.Errorf("stderr alone: %v, builds %v, disabled %v", err, f.ran("build"), e.next.CompileErrors)
	}
}

// Each failed attempt uncovers a different bad site. The initial build
// gets eight retries. The last diagnostic must survive the cutoff.
func TestBuildRetryLimit(t *testing.T) {
	p := calc()
	for i := range 10 {
		p.src["calc.go"] += fmt.Sprintf("func F%d(a, b int) int { return a + b }\n", i)
	}
	f := newFake(t, map[string]*fakePkg{"calc": p})
	f.mustRun(nil)
	builds := 0
	f.e.goRun = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		if args[0] == "test" {
			f.compileError = fmt.Sprintf("F%d ArithmeticOperator a - b", builds)
			builds++
		}
		out, stderr, err := f.goRun(ctx, args...)
		msg := strings.Replace(string(out), "cannot use x", fmt.Sprintf("cannot use x in F%d", builds-1), 1)
		return []byte(msg), stderr, err
	}
	_, err := f.e.build(t.Context(), []string{fakeModPath + "/calc"})
	if builds != 9 || err == nil || !strings.Contains(err.Error(), "cannot use x in F8") {
		t.Errorf("%d builds, error %v", builds, err)
	}
}

// A diagnostic can identify a site even when the replacement overlay
// cannot be written. Report the write error instead of retrying a stale build.
func TestReinstrumentWriteError(t *testing.T) {
	f := newFake(t, map[string]*fakePkg{"calc": calc()})
	f.mustRun(nil)
	f.compileError = "Add ArithmeticOperator a - b"
	out, _ := f.rejected()
	file := f.e.overlay[filepath.Join(f.root, "calc", "calc.go")]
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o755); err != nil {
		t.Fatal(err)
	}
	var pe *os.PathError
	if err := f.e.disableFailingSites(t.Context(), out); !errors.As(err, &pe) || pe.Path != file {
		t.Errorf("replacing %s: %v", file, err)
	}
}

// TestOverlayFiles: every replacement stays in the overlay directory, and
// the files outside the module root are told back from the compiler's
// errors.
func TestOverlayFiles(t *testing.T) {
	for rel, want := range map[string]string{
		"p/p.go":                  "overlay/p/p.go",
		"../../libs/math/math.go": "overlay/.up/.up/libs/math/math.go",
		"../x.go":                 "overlay/.up/x.go",
	} {
		got := overlayFile(rel)
		if got != want {
			t.Errorf("%s: %s, want %s", rel, got, want)
		}
		if back := relOfOverlay(strings.TrimPrefix(got, "overlay/")); back != rel {
			t.Errorf("%s: back %s", rel, back)
		}
	}
	if abs := filepath.Join(t.TempDir(), "x.go"); !strings.HasPrefix(overlayFile(abs), "overlay/.abs/") {
		t.Errorf("an absolute path: %s", overlayFile(abs))
	}
	root := filepath.Join(t.TempDir(), "m")
	modCache := filepath.Join(root, ".gomutator")
	e := &engine{root: root, cache: modCache}
	if got := fmt.Sprint(e.compileErrors(filepath.Join(modCache, "overlay", ".up", "libs", "math", "math.go") + ":3:4: undefined: x\n")); got != "[{../libs/math/math.go 3 4 undefined: x}]" {
		t.Errorf("errors %s", got)
	}
	cache := t.TempDir()
	e = &engine{cache: cache}
	if err := e.writeCache("overlay/.up/x.go", []byte("x")); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"../x.go", "overlay/../../x.go", ".."} {
		if err := e.writeCache(bad, []byte("x")); err == nil {
			t.Errorf("%s: written outside the cache", bad)
		}
	}
}

// TestAllErrors: every error of the mutated modules' packages, unless GOFLAGS
// sets -gcflags.
func TestAllErrors(t *testing.T) {
	pkg := func(mod string, target bool) *pkgData {
		return &pkgData{target: target, list: &listPkg{Module: &listModule{Path: mod}}}
	}
	e := &engine{pkgs: map[string]*pkgData{"w/a": pkg("w", true), "m/b": pkg("m", true), "m/c": pkg("m", true), "x/d": pkg("x", false)}}
	if got := fmt.Sprint(e.allErrors()); got != "[-gcflags=m/...=-e -gcflags=w/...=-e]" {
		t.Errorf("flags %s", got)
	}
	e.goFlags = "-mod=mod -gcflags=all=-N" // go env's: the environment's or the configuration file's
	if got := e.allErrors(); got != nil {
		t.Errorf("with GOFLAGS' -gcflags: %v", got)
	}
}
