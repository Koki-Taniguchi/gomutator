package engine

import (
	"archive/zip"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestLinkPrefix: the names the toolchain gives the init tasks, which the
// linker orders the packages by, are initSym's: the dot of a path's last
// element is %2e there, so that "q.v2_test" is before "q-thing", which is
// before "q.v2/_gomutatorhost". The order of the import paths, which the
// host's place was first decided by, is another.
func TestLinkPrefix(t *testing.T) {
	for _, c := range [][2]string{
		{"p", "p"}, {"example.com/m/p", "example.com/m/p"}, {"example.com/m/q.v2", "example.com/m/q%2ev2"},
		{"example.com/m/q.v2/a", "example.com/m/q.v2/a"}, {"gopkg.in/yaml.v3", "gopkg.in/yaml%2ev3"}, {"gopkg.in/yaml.v3_test", "gopkg.in/yaml%2ev3_test"},
		{"a b/c%d\"e\x7fé.f", "a%20b/c%25d%22e%7f%c3%a9%2ef"}, {"main", "main"}, {"a.b", "a%2eb"},
	} {
		if got := linkPrefix(c[0]); got != c[1] {
			t.Errorf("linkPrefix(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	if testing.Short() {
		t.Skip("builds a program")
	}
	// What the toolchain does: every package has something to initialize,
	// and so an init task.
	dirs := []string{"p", "q.v2", "q.v2/a", "a.b/c.d", "q-thing", "x_y", "UP", "t~x", "p+q", "q.v2/_gomutatorhost", "_gomutatorhost_q.v2", "0.1"}
	files := map[string]string{"go.mod": "module ex.example/m.x\n\ngo 1.27\n"}
	main := "package main\n\nimport (\n"
	for i, d := range dirs {
		files[d+"/p.go"] = fmt.Sprintf("package p%d\n\nvar V = map[int]int{1: %d}\n", i, i+1)
		main += fmt.Sprintf("\t_ \"ex.example/m.x/%s\"\n", d)
	}
	files["main.go"] = main + ")\n\nfunc main() {}\n"
	// The external test package of a package whose name has a dot.
	files["q.v2/x_test.go"] = "package p1_test\n\nimport \"testing\"\n\nvar X = map[int]int{1: 3}\n\nfunc TestX(t *testing.T) {}\n"
	dir := t.TempDir()
	for name, src := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	syms := func(args ...string) map[string]bool {
		t.Helper()
		bin := filepath.Join(t.TempDir(), "bin")
		build := exec.Command("go", append(append(slices.Clone(args[:1]), "-o", bin), args[1:]...)...)
		build.Dir = dir
		build.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		out, err := exec.Command("go", "tool", "nm", bin).Output()
		if err != nil {
			t.Fatal(err)
		}
		tasks := map[string]bool{}
		for line := range strings.Lines(string(out)) {
			if f := strings.Fields(line); len(f) > 0 && strings.HasSuffix(f[len(f)-1], "..inittask") {
				tasks[f[len(f)-1]] = true
			}
		}
		return tasks
	}
	tasks := syms("build", ".")
	for _, d := range dirs {
		if want := initSym("ex.example/m.x/" + d); !tasks[want] {
			t.Errorf("%s: no symbol %s in the program; its init tasks:\n%s", d, want, strings.Join(slices.Sorted(func(yield func(string) bool) {
				for s := range tasks {
					if strings.Contains(s, "ex.example") && !yield(s) {
						return
					}
				}
			}), "\n"))
		}
	}
	if tasks := syms("test", "-c", "./q.v2"); !tasks[initSym("ex.example/m.x/q.v2_test")] || !tasks[initSym("ex.example/m.x/q.v2")] {
		t.Errorf("the test binary of q.v2: no init task named %s and %s", initSym("ex.example/m.x/q.v2_test"), initSym("ex.example/m.x/q.v2"))
	}
}

// linkOrder is the linker's order of initialization (cmd/link, inittask.go)
// of the packages deps has (import path -> imports): again and again, of the
// packages whose imports are all initialized, the one whose init task has
// the least name.
func linkOrder(deps map[string][]string) []string {
	done := map[string]bool{}
	var order []string
	for len(order) < len(deps) {
		next := ""
		for p, imports := range deps {
			if !done[p] && !slices.ContainsFunc(imports, func(d string) bool { return !done[d] }) && (next == "" || initSym(p) < initSym(next)) {
				next = p
			}
		}
		if next == "" {
			panic("an import cycle")
		}
		done[next] = true
		order = append(order, next)
	}
	return order
}

// TestPickHost: with the place pickHost picks for a host, the linker's
// order of the other packages is the one without the host, whatever the
// packages' paths and imports (InitOrder.lean, host_between); and where it
// picks none, no candidate keeps it for every program with these paths. The
// rule it replaces, the first candidate when its import path is before the
// importer's, changes the order of the case found (Codex review 23, 1).
func TestPickHost(t *testing.T) {
	// As found: q.v2's external test package, which does not import q.v2,
	// is before q-thing, which q.v2's tests import and which is before the
	// host in q.v2's directory.
	found := map[string][]string{"m/q.v2_test": {"m/trace"}, "m/q.v2": {"m/q-thing", "m/trace"}, "m/q-thing": {"m/trace"}, "m/trace": nil}
	linked := []string{"m/q.v2", "m/q-thing", "m/trace", "m/q.v2_test"}
	cands := []string{"m/q.v2/" + hostDirName, "m/" + hostDirName + "_q.v2"}
	if cands[0] >= "m/q.v2_test" {
		t.Fatalf("the case: %s is before the external test package by its path", cands[0])
	}
	if i := pickHost("m/q.v2_test", cands, linked); i != 1 {
		t.Errorf("q.v2: candidate %d, want the directory beside the package's", i)
	}
	if i := pickHost("m/q.v2_test", cands[:1], linked); i != -1 {
		t.Errorf("q.v2, in its directory alone: candidate %d, want none (q-thing is between)", i)
	}
	if i := pickHost("m/q.v2_test", cands[:1], []string{"m/q.v2", "m/trace", "m/q.v2_test", "m/qa"}); i != 0 {
		t.Errorf("q.v2 with nothing between: candidate %d, want 0", i)
	}
	with := func(deps map[string][]string, w, h string) []string {
		d := map[string][]string{h: {"m/trace"}}
		for p, imports := range deps {
			d[p] = imports
		}
		d[w] = append(slices.Clone(d[w]), h)
		return slices.DeleteFunc(linkOrder(d), func(p string) bool { return p == h })
	}
	if got, want := with(found, "m/q.v2_test", cands[0]), linkOrder(found); slices.Equal(got, want) {
		t.Errorf("the case does not show: the host in q.v2's directory keeps the order %v", want)
	}

	names := []string{"q", "q.v2", "q.v2/a", "q.v2/Z", "q-thing", "q_a", "qa", "q0", "Q", "q.a", "a.b", "p", "p_test", "p/Z", "p.x/y", "p-x", "0", "zz", "z.9"}
	r := rand.New(rand.NewPCG(23, 1))
	picked, none := 0, 0
	for range 3000 {
		// A program: packages that import earlier ones, at random.
		ps := slices.Clone(names)
		r.Shuffle(len(ps), func(i, j int) { ps[i], ps[j] = ps[j], ps[i] })
		ps = ps[:3+r.IntN(6)]
		deps := map[string][]string{}
		for i, p := range ps {
			deps["m/"+p] = nil
			for _, q := range ps[:i] {
				if r.IntN(3) == 0 {
					deps["m/"+p] = append(deps["m/"+p], "m/"+q)
				}
			}
		}
		// The importer: one of them, or its external test package.
		wi := r.IntN(len(ps))
		tested := "m/" + ps[wi]
		w := tested
		if r.IntN(2) == 0 {
			w = tested + "_test"
			if _, ok := deps[w]; ok {
				continue // a package has the path
			}
			deps[w] = []string{tested}
			for _, q := range ps {
				if q != ps[wi] && r.IntN(3) == 0 {
					deps[w] = append(deps[w], "m/"+q)
				}
			}
		}
		cands := []string{tested + "/" + hostDirName}
		if r.IntN(4) > 0 {
			cands = append(cands, path.Dir(tested)+"/"+hostDirName+"_"+path.Base(tested))
		}
		want := linkOrder(deps)
		// The host waits for some of what the importer waits for.
		var reach []string
		var walk func(p string)
		walk = func(p string) {
			for _, d := range deps[p] {
				if !slices.Contains(reach, d) {
					reach = append(reach, d)
					walk(d)
				}
			}
		}
		walk(w)
		slices.Sort(reach)
		var hdeps []string
		for _, d := range reach {
			if r.IntN(2) == 0 {
				hdeps = append(hdeps, d)
			}
		}
		order := func(h string) []string {
			d := map[string][]string{h: hdeps}
			for p, imports := range deps {
				d[p] = imports
			}
			d[w] = append(slices.Clone(d[w]), h)
			return slices.DeleteFunc(linkOrder(d), func(p string) bool { return p == h })
		}
		i := pickHost(w, cands, slices.Collect(func(yield func(string) bool) {
			for p := range deps {
				if !yield(p) {
					return
				}
			}
		}))
		if i < 0 {
			none++
			// Each candidate has a package between the importer and itself.
			for _, c := range cands {
				if !slices.ContainsFunc(want, func(y string) bool { return initSym(w) < initSym(y) && initSym(y) < initSym(c) }) {
					t.Fatalf("%v, importer %s: %s not picked, with no package between", deps, w, c)
				}
			}
			continue
		}
		picked++
		if got := order(cands[i]); !slices.Equal(got, want) {
			t.Fatalf("%v, importer %s, host %s (imports %v):\norder %v\nwant  %v", deps, w, cands[i], hdeps, got, want)
		}
	}
	if picked < 1000 || none < 20 {
		t.Errorf("%d programs with a place picked, %d with none: the generator does not cover both", picked, none)
	}
}

// TestRowPkg: the rows of a test binary's dependencies, as go list names
// them, stand for the packages they are built from. The external test
// package of p, "p_test [p.test]", is built from p's test files: it is not
// the package of a directory named p_test, whose files the binary does not
// link (Codex review 23, 12: they were among the binary's files, and their
// declarations in the hashes of p's tests).
func TestRowPkg(t *testing.T) {
	root := t.TempDir()
	mod := &listModule{Path: "example.com/m", Main: true, Dir: root}
	dir := func(name string) string { return filepath.Join(root, name) }
	pkg := func(ip, name, d string, files ...string) *listPkg {
		return &listPkg{ImportPath: ip, Name: name, Dir: dir(d), GoFiles: files, Module: mod}
	}
	p := pkg("example.com/m/p", "p", "p", "p.go")
	p.TestGoFiles, p.XTestGoFiles = []string{"p_test.go"}, []string{"x_test.go"}
	real := pkg("example.com/m/p_test", "other", "p_test", "o.go")
	q := pkg("example.com/m/q", "q", "q", "q.go")
	pForTest := pkg("example.com/m/p [example.com/m/p.test]", "p", "p", "p.go")
	pForTest.ForTest = "example.com/m/p"
	xtest := pkg("example.com/m/p_test [example.com/m/p.test]", "p_test", "p")
	xtest.ForTest = "example.com/m/p"
	qForTest := pkg("example.com/m/q [example.com/m/p.test]", "q", "q", "q.go")
	qForTest.ForTest = "example.com/m/p"
	for _, c := range []struct {
		name string
		deps []string
		want []string // the files of the binary
	}{
		{"its own external test package", []string{pForTest.ImportPath, xtest.ImportPath, "testing"}, []string{"p/p.go"}},
		{"with a package built for its tests", []string{pForTest.ImportPath, xtest.ImportPath, qForTest.ImportPath}, []string{"p/p.go", "q/q.go"}},
		{"the directory p_test linked, no external test package", []string{pForTest.ImportPath, real.ImportPath}, []string{"p/p.go", "p_test/o.go"}},
	} {
		e := &engine{root: root, modPath: "example.com/m", cfg: Config{}}
		list := []*listPkg{p, real, q, pForTest, xtest, qForTest, testMainRow(p.ImportPath, p.Dir, mod, c.deps...)}
		if err := e.readPackages(list); err != nil {
			t.Fatal(err)
		}
		for _, d := range e.pkgs {
			for _, n := range d.list.GoFiles {
				d.files = append(d.files, &FileState{Rel: e.rel(filepath.Join(d.list.Dir, n))})
			}
		}
		got := e.linkedFiles(p.ImportPath)
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: the binary's files %v, want %v", c.name, got, c.want)
		}
	}
	e := &engine{root: root, modPath: "example.com/m"}
	if err := e.readPackages([]*listPkg{p, real, q, pForTest, xtest, qForTest}); err != nil {
		t.Fatal(err)
	}
	for row, want := range map[string]string{
		"testing": "testing", p.ImportPath: p.ImportPath, real.ImportPath: real.ImportPath,
		pForTest.ImportPath: p.ImportPath, qForTest.ImportPath: q.ImportPath, xtest.ImportPath: "",
	} {
		if got := e.rowPkg(row); got != want {
			t.Errorf("rowPkg(%q) = %q, want %q", row, got, want)
		}
	}
	// The external test package of a package in a directory named a.test,
	// whose import path the main of a's tests has too, in a's directory.
	a := pkg("example.com/m/a", "a", "a", "a.go")
	a.TestGoFiles = []string{"a_test.go"}
	dot := pkg("example.com/m/a.test", "dot", "a.test", "d.go")
	dot.XTestGoFiles = []string{"x_test.go"}
	dotX := pkg("example.com/m/a.test_test [example.com/m/a.test.test]", "dot_test", "a.test")
	dotX.ForTest = dot.ImportPath
	for _, list := range [][]*listPkg{
		{a, dot, dotX, testMainRow(a.ImportPath, a.Dir, mod)},
		{a, testMainRow(a.ImportPath, a.Dir, mod), dot, dotX},
	} {
		e := &engine{root: root, modPath: "example.com/m"}
		if err := e.readPackages(list); err != nil {
			t.Fatal(err)
		}
		if got := e.rowPkg(dotX.ImportPath); got != "" {
			t.Errorf("the external test package of a.test, beside the main of a's tests: rowPkg = %q", got)
		}
	}
}

// TestExternalTestRow: the row "p_test [p.test]" of p's test binary is p's
// external test package, not the package of the directory p_test beside p,
// which the binary does not link: its files are not the binary's, and an
// edit of them leaves the verdicts of p's tests as they are (Codex review
// 23, finding 12: the row was read as the package, by its import path).
func TestExternalTestRow(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go":           "package p\n\nfunc F(x int) bool { return x == 0 }\n",
		"p/p_test.go":      "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tt.Fatal(\"changed\")\n\t}\n}\n",
		"p/x_test.go":      "package p_test\n\nimport \"testing\"\n\nfunc TestIndependent(t *testing.T) {}\n",
		"p_test/o.go":      "package other\n\nfunc OtherOnly() int { return 1 }\n",
		"p_test/o_test.go": "package other\n\nimport \"testing\"\n\nfunc TestOther(t *testing.T) {\n\tif OtherOnly() != 1 {\n\t\tt.Fail()\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	if m := find(t, res, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Fatalf("%+v", m)
	}
	snap := loadSnapshot(filepath.Join(dir, ".gomutator", "snapshot.json"))
	if files := snap.Binaries["example.com/m/p"].Files; slices.Contains(files, "p_test/o.go") || !slices.Contains(files, "p/p.go") {
		t.Errorf("the files of p's test binary: %v", files)
	}
	if files := snap.Binaries["example.com/m/p_test"].Files; !slices.Contains(files, "p_test/o.go") {
		t.Errorf("the files of the test binary of the package in p_test: %v", files)
	}
	// The other package's function has another result type: its tests run
	// again, p's do not.
	edit(t, filepath.Join(dir, "p_test", "o.go"), "func OtherOnly() int", "func OtherOnly() uint")
	res = run(t, dir, nil)
	if m := find(t, res, "F", "EqualityOperator", "x != 0"); m.Status != Killed || !m.Reused {
		t.Errorf("after an edit of the package in p_test: %+v", m)
	}
	others := 0
	for _, m := range res.Mutants {
		if m.Func == "OtherOnly" {
			others++
			if m.Reused {
				t.Errorf("a mutant of the package edited: %+v", m)
			}
		}
	}
	if others == 0 {
		t.Error("no mutant of the package edited")
	}
}

// TestHostCollisionWithReplacedModule covers Review 24 #12: an unused required
// and locally replaced module whose path collides with a generated host import
// path must fail both cold and warm runs before any cached verdict is reused.
func TestHostCollisionWithReplacedModule(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { if F(1) { t.Fatal(\"bad\") } }\n",
	})
	cacheDir := filepath.Join(t.TempDir(), "cache")
	r1 := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
	if m := find(t, r1, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Fatalf("r1 status=%s, want Killed", m.Status)
	}
	other := filepath.Join(dir, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	hostPath := "example.com/m/p/" + hostDirName
	if err := os.WriteFile(filepath.Join(other, "go.mod"), []byte("module "+hostPath+"\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "h.go"), []byte("package h\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gomod := "module example.com/m\n\ngo 1.27\n\nrequire " + hostPath + " v0.0.0\n\nreplace " + hostPath + " => ./other\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		noCache bool
		cache   string
	}{
		{"warm_cache", false, cacheDir},
		{"no_cache", true, t.TempDir()},
	} {
		_, err := Run(t.Context(), Config{Dir: dir, CacheDir: tc.cache, NoCache: tc.noCache, Jobs: 1})
		if err == nil || !strings.Contains(err.Error(), hostPath+" already exists") {
			t.Errorf("%s: err=%v, want host path collision error for %s", tc.name, err, hostPath)
		}
	}
}

// TestHostCollisionReadOnlyProxy covers Review 25 #3: with GOFLAGS=-mod=mod and
// a GOPROXY serving an unused module at <mod>/p/_gomutatorhost, the collision
// check must stay read-only and never download the module or modify go.mod/go.sum.
func TestHostCollisionReadOnlyProxy(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { if F(1) { t.Fatal(\"bad\") } }\n",
	})
	hostPath := "example.com/m/p/" + hostDirName
	proxy := t.TempDir()
	vdir := filepath.Join(proxy, filepath.FromSlash(hostPath), "@v")
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		t.Fatal(err)
	}
	gm := "module " + hostPath + "\n\ngo 1.27\n"
	if err := os.WriteFile(filepath.Join(vdir, "list"), []byte("v0.1.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vdir, "v0.1.0.info"), []byte(`{"Version":"v0.1.0","Time":"2025-01-02T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vdir, "v0.1.0.mod"), []byte(gm), 0o644); err != nil {
		t.Fatal(err)
	}
	zf, err := os.Create(filepath.Join(vdir, "v0.1.0.zip"))
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for name, body := range map[string]string{
		hostPath + "@v0.1.0/go.mod": gm,
		hostPath + "@v0.1.0/h.go":   "package original\n",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}
	origMod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOPROXY", "file:///"+strings.TrimPrefix(filepath.ToSlash(proxy), "/"))
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GONOSUMDB", "*")
	t.Setenv("GOMODCACHE", t.TempDir())
	res, err := Run(t.Context(), Config{Dir: dir, CacheDir: t.TempDir(), Jobs: 1})
	if err != nil {
		t.Fatalf("Run failed under GOFLAGS=-mod=mod: %v", err)
	}
	if m := find(t, res, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("status=%s, want Killed", m.Status)
	}
	afterMod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if string(afterMod) != string(origMod) {
		t.Errorf("go.mod modified:\n%s\nwant:\n%s", afterMod, origMod)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.sum")); err == nil {
		t.Error("go.sum was created")
	}
}

// TestRuntimeCollisionWithReplacedModule covers Review 25 #8: a replaced module
// at <main>/gomutatorrt that gains a root Go file after caching must stop both
// warm and cold runs before reusing cached verdicts.
func TestRuntimeCollisionWithReplacedModule(t *testing.T) {
	endToEnd(t)
	rtPath := "example.com/m/gomutatorrt"
	dir := module(t, map[string]string{
		"other/go.mod":     "module " + rtPath + "\n\ngo 1.27\n",
		"other/sub/sub.go": "package sub\n",
		"p/p.go":           "package p\n\nimport _ \"" + rtPath + "/sub\"\n\nfunc F(x int) bool { return x == 0 }\n",
		"p/p_test.go":      "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { if F(1) { t.Fatal(\"bad\") } }\n",
	})
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n\ngo 1.27\n\nrequire "+rtPath+" v0.0.0\n\nreplace "+rtPath+" => ./other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(t.TempDir(), "cache")
	r1 := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
	if m := find(t, r1, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Fatalf("r1 status=%s, want Killed", m.Status)
	}
	rootGo := filepath.Join(dir, "other", "root.go")
	if err := os.WriteFile(rootGo, []byte("package different\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		noCache bool
		cache   string
	}{
		{"warm_cache", false, cacheDir},
		{"no_cache", true, t.TempDir()},
	} {
		_, err := Run(t.Context(), Config{Dir: dir, CacheDir: tc.cache, NoCache: tc.noCache, Jobs: 1})
		if err == nil || !strings.Contains(err.Error(), rtPath+" already exists") {
			t.Errorf("%s: err=%v, want runtime path collision error for %s", tc.name, err, rtPath)
		}
	}
	if err := os.Remove(rootGo); err != nil {
		t.Fatal(err)
	}
	r2 := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
	if m := find(t, r2, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("after restore: status=%s, want Killed", m.Status)
	}
}

// TestWorkspaceVendorModeMismatch covers Review 26 #2: when a single-module
// vendor/modules.txt sits beside go.work (or a workspace vendor/modules.txt
// sits with GOWORK=off), reserved-path collision checks must match cmd/go and
// fall back to -mod=readonly rather than failing with inconsistent vendoring.
func TestWorkspaceVendorModeMismatch(t *testing.T) {
	endToEnd(t)
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/main\n\ngo 1.27\n")
	write("p/p.go", "package p\n\nfunc F(x int) bool { return x == 0 }\n")
	write("p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { if F(1) { t.Fatal(\"bad\") } }\n")
	write("dep/go.mod", "module example.com/dep\n\ngo 1.27\n")
	write("dep/dep.go", "package dep\n\nconst V = 1\n")
	write("member/go.mod", "module example.com/member\n\ngo 1.27\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ../dep\n")
	write("member/m.go", "package member\n\nimport \"example.com/dep\"\n\nvar X = dep.V\n")
	write("go.work", "go 1.27\n\nuse (\n\t.\n\t./member\n)\n")

	// Case 1: single-module vendor/modules.txt (no "## workspace") with go.work active.
	write("vendor/modules.txt", "# explicit\n")
	t.Setenv("GOWORK", filepath.Join(root, "go.work"))
	res, err := Run(t.Context(), Config{Dir: root, CacheDir: t.TempDir(), Jobs: 1, Patterns: []string{"./p"}})
	if err != nil {
		t.Fatalf("workspace with single-module vendor failed: %v", err)
	}
	if m := find(t, res, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("workspace+single-vendor status=%s, want Killed", m.Status)
	}

	// Case 2: workspace vendor/modules.txt ("## workspace") with GOWORK=off.
	write("vendor/modules.txt", "## workspace\n# example.com/dep v0.0.0 => ./dep\n## explicit; go 1.27\nexample.com/dep\n")
	t.Setenv("GOWORK", "off")
	res2, err := Run(t.Context(), Config{Dir: root, CacheDir: t.TempDir(), Jobs: 1, Patterns: []string{"./p"}})
	if err != nil {
		t.Fatalf("single module with workspace vendor failed: %v", err)
	}
	if m := find(t, res2, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("single+workspace-vendor status=%s, want Killed", m.Status)
	}
}
