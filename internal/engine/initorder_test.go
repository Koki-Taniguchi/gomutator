package engine

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// initOrderDirs are the directories of the packages of a module made by
// initOrderModule. Their paths sort around those gomutator adds for a
// package q: its host's ("q/_gomutatorhost") and its external test
// package's ("q_test"). The linker has the names of their init tasks,
// where the dot of a last element is "%2e": "q.v2_test" is before "q-x"
// there, and "q.v2/_gomutatorhost" after it, as "q.v2/Y" is.
var initOrderDirs = []string{"q", "q/Z", "q/a", "q-x", "q0", "q_a", "qa", "aa", "m", "zz", "q.v2", "q.v2/Y"}

// initOrderMods are the paths of the modules of initOrderModule: the linker
// takes the packages of the first before most of the standard library's,
// and so the host as soon as its imports are initialized; those of the
// second after all of them, the host among the module's packages.
var initOrderMods = []string{"example.com/m", "zz.example/m"}

// initOrderStd are imports with and without something to initialize, with
// and without package syscall among theirs.
var initOrderStd = []string{"errors", "os", "fmt", "syscall", "strings", "time", "sync/atomic", "unicode/utf8", "math/bits", "reflect"}

// initOrderModule writes a random module whose packages note, in package
// trace, the order in which their variables are initialized and their init
// functions run. The packages import one another, and the standard library's,
// at random; some have nothing to initialize; their tests are in the
// package, in the external test package or in both, with a TestMain or not.
// It returns the files and the directories of the packages. The module's
// path is mod.
func initOrderModule(seed uint64, mod string) (files map[string]string, dirs []string) {
	r := rand.New(rand.NewPCG(seed, 0))
	files = map[string]string{
		"trace/trace.go": "package trace\n\nvar Log []string\n\nfunc Add(s string) string { Log = append(Log, s); return s }\n",
	}
	dirs = slices.Clone(initOrderDirs)
	r.Shuffle(len(dirs), func(i, j int) { dirs[i], dirs[j] = dirs[j], dirs[i] })
	dirs = dirs[:6]
	// One package the others sort around: with a dot in every other module.
	if must := []string{"q", "q.v2"}[seed%2]; !slices.Contains(dirs, must) {
		dirs[r.IntN(len(dirs))] = must
	}
	name := func(dir string) string { return strings.NewReplacer("-", "", ".", "").Replace(path.Base(dir)) }
	imports := func(paths []string) string {
		var b strings.Builder
		b.WriteString("import (\n")
		for _, p := range paths {
			if p == mod+"/trace" || p == "os" && len(paths) > 3 || p == "path/filepath" || p == "strings" && len(paths) > 3 || p == "testing" {
				fmt.Fprintf(&b, "\t%q\n", p)
			} else {
				fmt.Fprintf(&b, "\t_ %q\n", p)
			}
		}
		b.WriteString(")\n\n")
		return b.String()
	}
	for i, dir := range dirs {
		n := name(dir)
		var deps []string
		for _, s := range initOrderStd {
			if r.IntN(5) == 0 {
				deps = append(deps, s)
			}
		}
		for _, d := range dirs[:i] { // the packages before it: no cycle
			if r.IntN(3) == 0 {
				deps = append(deps, mod+"/"+d)
			}
		}
		two := r.IntN(2) == 0
		a := "package " + n + "\n\n"
		b := "package " + n + "\n\nfunc viaB() string { return \"\" }\n"
		switch r.IntN(4) {
		case 0: // nothing to initialize
			if len(deps) > 0 {
				a += "import (\n"
				for _, p := range deps {
					a += "\t_ \"" + p + "\"\n"
				}
				a += ")\n\n"
			}
			a += "func Name() string { return \"" + dir + "\" }\n"
			if !two {
				a += "\nfunc viaB() string { return \"\" }\n"
			}
		default:
			a += "import (\n"
			for _, p := range deps {
				a += "\t_ \"" + p + "\"\n"
			}
			a += "\t\"" + mod + "/trace\"\n)\n\n"
			// A calls a function, of the other file if there is one: it
			// waits for what the function uses.
			a += "var A = trace.Add(\"" + dir + ".A\" + viaB())\n\nvar B = trace.Add(\"" + dir + ".B\")\n\n"
			if r.IntN(2) == 0 {
				a += "func init() { trace.Add(\"" + dir + ".init\") }\n\n"
			}
			a += "func Name() string { return A }\n"
			if !two {
				a += "\nfunc viaB() string { return \"\" }\n"
			} else if r.IntN(2) == 0 {
				b = "package " + n + "\n\nimport \"" + mod + "/trace\"\n\nvar C = trace.Add(\"" + dir + ".C\")\n\nfunc viaB() string { return C[:0] }\n\nfunc init() { trace.Add(\"" + dir + ".init2\") }\n"
			}
		}
		// The file of the files' variables is the first whatever the names
		// (declsName): the least the go command takes start with "0".
		names := [][2]string{{"a.go", "b.go"}, {"0.go", "00.go"}, {"0-a.go", "0_b.go"}, {"0!a.go", "0!b.go"}}[r.IntN(4)]
		files[dir+"/"+names[0]] = a
		if two {
			files[dir+"/"+names[1]] = b
		}

		dump := "func TestDump(t *testing.T) {\n\tif dir := os.Getenv(\"ORDER_OUT\"); dir != \"\" {\n" +
			"\t\tif err := os.WriteFile(filepath.Join(dir, \"" + path.Base(dir) + ".txt\"), []byte(strings.Join(trace.Log, \"\\n\")+\"\\n\"), 0o644); err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n\t}\n}\n"
		testMain := "\nfunc TestMain(m *testing.M) {\n\ttrace.Add(\"" + dir + ".TestMain\")\n\tos.Exit(m.Run())\n}\n"
		dumpImports := []string{"os", "path/filepath", "strings", "testing", mod + "/trace"}
		// The external tests import the package, or not (they wait then
		// for fewer packages than it: one the package's tests import can be
		// ready as they are), and any other: none imports them.
		var xdeps []string
		if r.IntN(3) != 0 {
			xdeps = append(xdeps, mod+"/"+dir)
		}
		for _, d := range dirs {
			if d != dir && r.IntN(3) == 0 {
				xdeps = append(xdeps, mod+"/"+d)
			}
		}
		in := "package " + n + "\n\n"
		ex := "package " + n + "_test\n\n"
		inVar := "var T = trace.Add(\"" + dir + ".T\")\n\n"
		exVar := "var X = trace.Add(\"" + dir + "_test.X\")\n\n"
		switch r.IntN(6) {
		case 0: // tests in the package
			files[dir+"/in_test.go"] = in + imports(dumpImports) + inVar + dump
		case 1: // external tests
			files[dir+"/ex_test.go"] = ex + imports(append(dumpImports, xdeps...)) + exVar + dump
		case 2: // both; the package's test file imports neither os nor testing
			files[dir+"/in_test.go"] = in + "import \"" + mod + "/trace\"\n\n" + inVar
			files[dir+"/ex_test.go"] = ex + imports(append(dumpImports, xdeps...)) + exVar + dump
		case 3: // a TestMain in the package
			files[dir+"/in_test.go"] = in + imports(dumpImports) + inVar + dump + testMain
		case 4: // a TestMain in the external tests
			files[dir+"/in_test.go"] = in + "import \"" + mod + "/trace\"\n\n" + inVar
			files[dir+"/ex_test.go"] = ex + imports(append(dumpImports, xdeps...)) + exVar + dump + testMain
		case 5: // external tests that import little: gomutator's TestMain goes there, or into the package's
			files[dir+"/in_test.go"] = in + imports(dumpImports) + inVar + dump
			files[dir+"/ex_test.go"] = ex + imports(append([]string{"testing"}, xdeps...)) + "func TestX(t *testing.T) {}\n"
		}
	}
	return files, dirs
}

// initTrace runs the test named test of a test binary of the package in dir
// with the runtime's trace of the packages' initialization
// (GODEBUG=inittrace=1) and returns the packages in the order they were
// initialized, and what the package's TestDump wrote, if it is the test: the
// module's own trace.
func initTrace(t *testing.T, bin, dir, test string, env ...string) (pkgs []string, trace string) {
	t.Helper()
	out := t.TempDir()
	cmd := exec.Command(bin, "-test.run=^"+test+"$", "-test.count=1")
	cmd.Dir = dir
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "GOMUTATOR_") && !strings.HasPrefix(e, "GODEBUG=") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(append(cmd.Env, "GODEBUG=inittrace=1", "ORDER_OUT="+out), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if stdout, err := cmd.Output(); err != nil {
		t.Fatalf("%s: %v\n%s\n%s", bin, err, stdout, stderr.String())
	}
	for line := range strings.Lines(stderr.String()) {
		if f := strings.Fields(line); len(f) > 2 && f[0] == "init" && strings.HasPrefix(f[2], "@") {
			pkgs = append(pkgs, f[1])
		}
	}
	b, err := os.ReadFile(filepath.Join(out, filepath.Base(dir)+".txt"))
	if err != nil && test == "TestDump" {
		t.Fatal(err)
	}
	return pkgs, string(b)
}

// checkInitOrder compares, for every package in dirs of the module in dir,
// the test binary go test builds with the one gomutator built: the packages
// are initialized in the same order, but for the ones gomutator adds or
// gives something to initialize (the module's), and so are the variables.
// It returns the module's trace of each, which the test named test wrote.
func checkInitOrder(t *testing.T, dir string, dirs []string, test string) (traces map[string]string) {
	t.Helper()
	traces = map[string]string{}
	goMod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	mod := strings.Fields(string(goMod))[1] + "/"
	plainDir := t.TempDir()
	for _, d := range dirs {
		base := filepath.Base(d)
		plain := filepath.Join(plainDir, base+".test")
		build := exec.Command("go", "test", "-c", "-vet=off", "-o", plain, "./"+d)
		build.Dir = dir
		build.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		bins, _ := filepath.Glob(filepath.Join(dir, ".gomutator", "bin", "*", base+".test"))
		if len(bins) != 1 {
			t.Fatalf("%s: binaries %v", d, bins)
		}
		pkgDir := filepath.Join(dir, filepath.FromSlash(d))
		wantPkgs, want := initTrace(t, plain, pkgDir, test)
		traces[d] = want
		in := func(p string) bool { return slices.Contains(wantPkgs, p) }
		if len(wantPkgs) < 5 || !in("os") || !in("testing") {
			t.Fatalf("%s: the runtime's trace of go test's binary: %v", d, wantPkgs)
		}
		for _, env := range [][]string{nil, {"GOMUTATOR_MODE=dry", "GOMUTATOR_OUT=" + filepath.Join(t.TempDir(), "records")}} {
			gotPkgs, got := initTrace(t, bins[0], pkgDir, test, env...)
			if got != want {
				t.Errorf("%s (%v): the module's trace:\n%swant:\n%s", d, env, got, want)
			}
			var same, added []string
			for _, p := range gotPkgs {
				if in(p) {
					same = append(same, p)
				} else {
					added = append(added, p)
				}
			}
			if !slices.Equal(same, wantPkgs) {
				t.Errorf("%s (%v): packages initialized in the order\n%v\nwant\n%v", d, env, same, wantPkgs)
			}
			// The host, and the module's packages that had nothing to
			// initialize and call Sys.
			host := func(p string) bool {
				// As the runtime names it: by the prefix of its symbols.
				return p == linkPrefix(mod+d+"/"+hostDirName) || p == linkPrefix(mod+path.Join(path.Dir(d), hostDirName+"_"+path.Base(d)))
			}
			if !slices.ContainsFunc(added, host) || slices.ContainsFunc(added, func(p string) bool { return !strings.HasPrefix(p, mod) }) {
				t.Errorf("%s (%v): packages with something to initialize added: %v", d, env, added)
			}
		}
	}
	return traces
}

// TestInitOrderOfBinaries: the test binaries gomutator builds initialize
// the packages, and each package's variables, in the order go test's do
// (spec/GomutatorSpec/InitOrder.lean): what a test sees of a package's
// initialization (a registry another package's init filled, a variable set
// from another's) is what it sees without gomutator, and so is every
// verdict that follows from it.
//
// The linker orders the packages that have something to initialize by
// their imports, and by their paths where the imports leave a choice. The
// runtime's package, which imported os and more, had every instrumented
// package wait for them, behind packages it came before.
func TestInitOrderOfBinaries(t *testing.T) {
	endToEnd(t)
	// As it was found: aa and zbeta, which do not import one another, note
	// their initialization in a third; zbeta, whose path sorts after aa's,
	// is another module's, not instrumented: aa went after it.
	t.Run("another module", func(t *testing.T) {
		dir := module(t, map[string]string{
			"sink/go.mod":  "module example.com/sink\n\ngo 1.27\n",
			"sink/sink.go": "package sink\n\nvar Log []string\n\nfunc Note(s string) { Log = append(Log, s) }\n",
			"beta/go.mod":  "module example.com/zbeta\n\ngo 1.27\n\nrequire example.com/sink v0.0.0\n\nreplace example.com/sink => ../sink\n",
			"beta/beta.go": "package zbeta\n\nimport \"example.com/sink\"\n\nfunc init() { sink.Note(\"zbeta\") }\n",
			"aa/aa.go":     "package aa\n\nimport \"example.com/sink\"\n\nfunc init() { sink.Note(\"aa\") }\n\nfunc F(x int) bool { return x == 0 }\n",
			// The tests are outside the package: it imports nothing that has
			// something to initialize, and is the first.
			"aa/aa_test.go": "package aa_test\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"strings\"\n\t\"testing\"\n\n\t\"example.com/m/aa\"\n\t\"example.com/sink\"\n\t_ \"example.com/zbeta\"\n)\n\n" +
				"func TestDump(t *testing.T) {\n\tif aa.F(1) {\n\t\tt.Error(\"F(1)\")\n\t}\n\tif dir := os.Getenv(\"ORDER_OUT\"); dir != \"\" {\n" +
				"\t\tif err := os.WriteFile(filepath.Join(dir, \"aa.txt\"), []byte(strings.Join(sink.Log, \"\\n\")+\"\\n\"), 0o644); err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n\t}\n}\n",
		})
		mod := filepath.Join(dir, "go.mod")
		b, err := os.ReadFile(mod)
		if err != nil {
			t.Fatal(err)
		}
		b = append(b, "\nrequire (\n\texample.com/zbeta v0.0.0\n\texample.com/sink v0.0.0\n)\n\nreplace (\n\texample.com/zbeta => ./beta\n\texample.com/sink => ./sink\n)\n"...)
		if err := os.WriteFile(mod, b, 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qam", "modules")
		run(t, dir, nil)
		if got := checkInitOrder(t, dir, []string{"aa"}, "TestDump")["aa"]; got != "aa\nzbeta\n" {
			t.Errorf("go test's order %q: the case is of aa before zbeta", got)
		}
	})
	seeds, err := strconv.Atoi(cmpOr(os.Getenv("INITORDER_SEEDS"), "2"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := range seeds {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			mod := initOrderMods[seed%len(initOrderMods)]
			files, dirs := initOrderModule(uint64(seed), mod)
			dir := moduleAt(t, mod, files)
			// The order is the build's: the binaries are what counts, not
			// the mutants' runs.
			run(t, dir, func(c *Config) { c.Shard, c.Shards = 1, 50 })
			checkInitOrder(t, dir, dirs, "TestDump")
		})
	}
}

// moduleAt is module, the module's path being mod.
func moduleAt(t *testing.T, mod string, files map[string]string) string {
	t.Helper()
	dir := module(t, files)
	if mod == "example.com/m" {
		return dir
	}
	name := filepath.Join(dir, "go.mod")
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, bytes.Replace(b, []byte("example.com/m"), []byte(mod), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-qam", "module path")
	return dir
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// TestHostNotAdded: where gomutator cannot add its host, or its TestMain,
// without changing the order of the packages' initialization, or without
// taking the place of a directory, it says so and runs nothing: test
// packages that import too little (they would wait for the host's imports,
// or the TestMain's, behind packages they came before), a directory with
// the host's name, at the first run and when it is added after one, a
// module of the workspace that has the host's import path.
func TestHostNotAdded(t *testing.T) {
	endToEnd(t)
	src := "package p\n\nfunc F(x int) bool { return x == 0 }\n"
	test := "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tt.Error(\"F(1)\")\n\t}\n}\n"
	little := "package p_test\n\nimport _ \"os\"\n\nfunc Helper() {}\n"
	example := "package p_test\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/p\"\n)\n\nfunc ExampleF() {\n\tfmt.Println(p.F(0))\n\t// Output: true\n}\n"
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		// Neither test package imports all the host does.
		"imports too little": {map[string]string{"p/p.go": src, "p/x_test.go": little}, "example.com/m/p: no test package can import gomutator's runtime for the tests without changing the order"},
		// The host fits (fmt), a TestMain does not: examples alone, in the
		// external test package, which lacks testing; no test file in the
		// package (Codex review 23, 10).
		"examples alone": {map[string]string{"p/p.go": src, "p/x_test.go": example}, "example.com/m/p: no test package for the TestMain gomutator adds, which imports os and testing"},
		"a directory":    {map[string]string{"p/p.go": src, "p/p_test.go": test, "p/_gomutatorhost/x.txt": "x\n"}, "_gomutatorhost already exists in "},
		// The init task of Q-thing is between the external test package's
		// ("Q%2ev2_test") and the host's, in the package's directory and
		// beside it.
		"a package between": {map[string]string{
			"Q.v2/p.go": src, "Q-thing/y.go": "package y\n\nimport _ \"os\"\n",
			"Q.v2/x_test.go": "package p_test\n\nimport (\n\t\"testing\"\n\n\t_ \"example.com/m/Q-thing\"\n)\n\nfunc TestX(t *testing.T) {}\n",
		}, "example.com/m/Q.v2: gomutator's runtime for the tests would change the order in which the packages are initialized: a package the tests link sorts between example.com/m/Q.v2_test and each place for it (example.com/m/Q.v2/_gomutatorhost, example.com/m/_gomutatorhost_Q.v2)"},
	} {
		dir := module(t, c.files)
		_, err := Run(t.Context(), Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 2})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// An external test package that imports fmt only (examples), or too
	// little for the host, beside tests in the package: the host imports
	// nothing more than one of them does.
	for name, x := range map[string]string{"examples": example, "little": little} {
		dir := module(t, map[string]string{"p/p.go": src, "p/p_test.go": test, "p/x_test.go": x})
		if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Errorf("%s in the external test package: %+v", name, m)
		}
		checkInitOrder(t, dir, []string{"p"}, "TestF")
	}
	// The directory is added after a run: the next one stops too, though
	// no file it reads changed (Codex review 23, 11: it reported the
	// verdicts of the last, having started nothing).
	dir := module(t, map[string]string{"p/p.go": src, "p/p_test.go": test})
	run(t, dir, nil)
	if err := os.Mkdir(filepath.Join(dir, "p", "_gomutatorhost"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(t.Context(), Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 2}); err == nil || !strings.Contains(err.Error(), "_gomutatorhost already exists in ") {
		t.Errorf("the directory added after a run: %v", err)
	}
	// A module of the workspace has the host's import path, from another
	// directory: the go command would find the package in both.
	dir = module(t, map[string]string{
		"a/go.mod": "module example.com/w\n\ngo 1.27\n", "a/p/p.go": src, "a/p/p_test.go": test,
		"b/go.mod": "module example.com/w/p/_gomutatorhost\n\ngo 1.27\n", "b/b.go": "package b\n",
		"go.work": "go 1.27\n\nuse (\n\t./a\n\t./b\n)\n",
	})
	t.Setenv("GOWORK", filepath.Join(dir, "go.work"))
	_, err := Run(t.Context(), Config{Dir: filepath.Join(dir, "a"), CacheDir: filepath.Join(dir, "a", ".gomutator"), Jobs: 2})
	if err == nil || !strings.Contains(err.Error(), "example.com/w/p/_gomutatorhost already exists in the module example.com/w/p/_gomutatorhost of the workspace") {
		t.Errorf("a module of the workspace at the host's import path: %v", err)
	}
}

// TestHostPlaces: the host of a tested package is imported by a new
// external test package where one can be made, by the one that exists or by
// the package's tests where they import all it does; and it goes where its
// init task keeps the linker's order (pickHost), by the names of the init
// tasks, not by the import paths.
func TestHostPlaces(t *testing.T) {
	const m = "example.com/m"
	mod := &listModule{Path: m, Main: true, Dir: "/m"}
	host := []string{"errors", "io", "os", "reflect", "runtime", "slices", "strconv", "sync", "sync/atomic", "time", "fmt"}
	for _, c := range []struct {
		name          string
		ip            string
		tests, xtests bool
		deps, xdeps   []string // of the package's tests, of the external test package
		linked        []string // besides the test packages
		want          string   // the host's import path and its importer, or an error
	}{
		{"no external test package", m + "/p", true, false, host, nil, nil, m + "/p/_gomutatorhost p_test new"},
		{"no test in the package either", m + "/p", false, false, nil, nil, nil, m + "/p/_gomutatorhost p_test new"},
		{"an external test package", m + "/p", true, true, host, host, nil, m + "/p/_gomutatorhost p_test"},
		{"the root of the module", m, false, true, nil, host, nil, m + "/_gomutatorhost m_test"},
		// A dot in the last element: its init task is before those of the
		// directory's packages, the host's in the directory after it.
		{"a dot, nothing between", m + "/q.v2", false, true, nil, host, []string{m + "/qa", m + "/q"}, m + "/_gomutatorhost_q.v2 q_test"},
		{"a dot, a package between", m + "/q.v2", false, true, nil, host, []string{m + "/q-thing"}, m + "/_gomutatorhost_q.v2 q_test"},
		{"a dot in the root", "gopkg.in/yaml.v3", false, true, nil, host, []string{"gopkg.in/yaml.v3/internal/x", "gopkg.in/check.v1"}, "gopkg.in/yaml.v3/_gomutatorhost yaml_test"},
		{"a dot in the root, a package between", "gopkg.in/yaml.v3", false, true, nil, host, []string{"gopkg.in/yaml.v3/Z"}, "would change the order in which the packages are initialized: a package the tests link sorts between gopkg.in/yaml.v3_test and each place"},
		// A capital: both places are after the external test package, the
		// one beside the package after the one in it.
		{"a dot and a capital, a package between", m + "/Q.v2", false, true, nil, host, []string{m + "/Q.v2/A"}, "would change the order"},
		{"a dot and a capital, a package after the first place", m + "/Q.v2", false, true, nil, host, []string{m + "/Z"}, m + "/Q.v2/_gomutatorhost q_test"},
		// The external test package imports too little: the package's tests.
		{"the package's tests", m + "/p", true, true, host, []string{"os"}, nil, m + "/_gomutatorhost_p p"},
		{"the package's tests, in the root", m, true, true, host, []string{"os"}, nil, m + "/_gomutatorhost m"},
		{"the package's tests, in the root, a package between", m, true, true, host, []string{"os"}, []string{m + "/Z"}, "would change the order"},
		{"neither", m + "/p", true, true, []string{"os"}, []string{"os"}, nil, "neither the external test package nor the package's tests import all of them"},
		{"no test in the package", m + "/p", false, true, nil, []string{"os"}, nil, "neither the external test package nor the package's tests import all of them"},
		// A package the tests link has the import path of a new external
		// test package.
		{"the path taken", m + "/p", true, false, host, nil, []string{m + "/p_test"}, m + "/_gomutatorhost_p p"},
		{"the path taken, too little", m + "/p", true, false, []string{"os"}, nil, []string{m + "/p_test"}, "a package the tests link has the import path of a new external test package (" + m + "/p_test)"},
		{"the path of another's", m + "/p", true, false, host, nil, []string{m + "/q_test"}, m + "/p/_gomutatorhost p_test new"},
	} {
		name := path.Base(c.ip)
		if i := strings.IndexByte(name, '.'); i >= 0 {
			name = name[:i]
		}
		name = strings.ToLower(name)
		lp := &listPkg{ImportPath: c.ip, Name: name, Dir: "/m" + strings.TrimPrefix(c.ip, m), GoFiles: []string{"p.go"}, Module: mod}
		if !strings.HasPrefix(c.ip, m) {
			lp.Module, lp.Dir = &listModule{Path: c.ip, Main: true, Dir: "/y"}, "/y"
		}
		e := &engine{testDeps: map[string][]string{}, variantDeps: map[string][]string{}}
		in, ex := c.ip+" ["+c.ip+".test]", c.ip+"_test ["+c.ip+".test]"
		e.testDeps[c.ip] = append([]string{"testing", "os"}, c.linked...)
		if c.tests {
			lp.TestGoFiles = []string{"p_test.go"}
			e.variantDeps[in] = c.deps
		}
		e.testDeps[c.ip] = append(e.testDeps[c.ip], in)
		if c.xtests {
			lp.XTestGoFiles = []string{"x_test.go"}
			e.variantDeps[ex] = c.xdeps
			e.testDeps[c.ip] = append(e.testDeps[c.ip], ex)
		}
		h, err := e.placeHost(&pkgData{list: lp})
		got := ""
		if err != nil {
			got = err.Error()
		} else {
			got = h.path + " " + h.pkg
			if h.newExt {
				got += " new"
			}
			if want := filepath.Join(filepath.FromSlash(lp.Dir), hostDirName); h.path == c.ip+"/"+hostDirName && h.dir != want {
				t.Errorf("%s: directory %s, want %s", c.name, h.dir, want)
			}
			if want := filepath.Join(filepath.Dir(filepath.FromSlash(lp.Dir)), hostDirName+"_"+path.Base(c.ip)); h.path != c.ip+"/"+hostDirName && h.dir != want {
				t.Errorf("%s: directory %s, want %s", c.name, h.dir, want)
			}
		}
		if err == nil && got != c.want || err != nil && !strings.Contains(got, c.want) {
			t.Errorf("%s: %s, want %q", c.name, got, c.want)
		}
	}
	// A package of the build (another module's) has the host's import path.
	lp := &listPkg{ImportPath: m + "/p", Name: "p", Dir: filepath.Join(t.TempDir(), "p"), GoFiles: []string{"p.go"}, TestGoFiles: []string{"p_test.go"}, Module: mod}
	e := &engine{order: []string{lp.ImportPath}, pkgs: map[string]*pkgData{lp.ImportPath: {list: lp}, m + "/p/" + hostDirName: {list: &listPkg{}}}}
	if err := e.placeHosts(t.Context()); err == nil || !strings.Contains(err.Error(), "a package has the import path "+m+"/p/"+hostDirName) {
		t.Errorf("a package at the host's import path: %v", err)
	}
	delete(e.pkgs, m+"/p/"+hostDirName)
	if err := e.placeHosts(t.Context()); err != nil || e.pkgs[lp.ImportPath].host == nil {
		t.Errorf("no package at the host's import path: %v", err)
	}
}

// TestHostKeepsOrder: the binaries in which the host, placed by the order
// of the import paths and imported by a new external test package whatever
// the binary linked, changed what the tests saw (Codex review 23, 1 and 10).
// The module's path is after the standard library's packages: in
// example.com/m the linker takes the host before most of them, as soon as
// its imports are initialized, wherever it is among the module's packages.
func TestHostKeepsOrder(t *testing.T) {
	endToEnd(t)
	const mod = "zz.example/m"
	const fn = "\nfunc F(x int) bool { return x == 0 }\n"
	const trace = "package trace\n\nvar S string\n\nfunc Note(v string) { S += v }\n"
	// A dot in the package's last element. The external test package,
	// which does not import the package, and q-thing wait for the same
	// packages: the init task of the first ("q%2ev2_test") is before
	// q-thing's, and so its init (X) before q-thing's (Y). The host in the
	// package's directory ("q.v2/_gomutatorhost") is after q-thing: the
	// external test package, waiting for it, went after q-thing too.
	for order, want := range map[string]string{"YX": Survived, "XY": Killed} {
		dir := moduleAt(t, mod, map[string]string{
			"trace/trace.go":  trace,
			"q-thing/y.go":    "package y\n\nimport (\n\t_ \"testing\"\n\n\t\"" + mod + "/trace\"\n)\n\nfunc init() { trace.Note(\"Y\") }\n",
			"q.v2/p.go":       "package p\n" + fn,
			"q.v2/in_test.go": "package p\n\nimport (\n\t\"testing\"\n\n\t_ \"" + mod + "/q-thing\"\n\t\"" + mod + "/trace\"\n)\n\nfunc TestF(t *testing.T) {\n\tif F(1) && trace.S == \"" + order + "\" {\n\t\tt.Fatal(\"changed\", trace.S)\n\t}\n}\n",
			"q.v2/out_test.go": "package p_test\n\nimport (\n\t\"testing\"\n\n\t\"" + mod + "/trace\"\n)\n\nfunc init() { trace.Note(\"X\") }\n\n" +
				"func TestExternal(t *testing.T) {}\n",
		})
		if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != want {
			t.Errorf("the mutant a test kills where the order is %s: %s, want %s (go test's order is XY)", order, m.Status, want)
		}
		checkInitOrder(t, dir, []string{"q.v2"}, "TestF")
	}
	// A package the package's tests import has the import path of a new
	// external test package: the package's tests import the host.
	dir := moduleAt(t, mod, map[string]string{
		"trace/trace.go": trace,
		"p/p.go":         "package p\n" + fn,
		"p_test/lib.go":  "package external\n\nimport \"" + mod + "/trace\"\n\nvar S = \"ok\"\n\nfunc init() { trace.Note(\"E\") }\n",
		"p/p_test.go":    "package p\n\nimport (\n\t\"testing\"\n\n\tx \"" + mod + "/p_test\"\n)\n\nfunc TestF(t *testing.T) {\n\tif F(1) && x.S == \"ok\" {\n\t\tt.Fatal(\"changed\")\n\t}\n}\n",
	})
	if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("a package at the import path of the external test package: %+v", m)
	}
	// The binary links that package: its files are the binary's.
	if files := loadSnapshot(filepath.Join(dir, ".gomutator", "snapshot.json")).Binaries[mod+"/p"].Files; !slices.Contains(files, "p_test/lib.go") {
		t.Errorf("the files of the binary that links the package in p_test: %v", files)
	}
	checkInitOrder(t, dir, []string{"p"}, "TestF")
}
