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
// package's ("q_test").
var initOrderDirs = []string{"q", "q/Z", "q/a", "q-x", "q0", "q_a", "qa", "aa", "m", "zz"}

// initOrderStd are imports with and without something to initialize, with
// and without package syscall among theirs.
var initOrderStd = []string{"errors", "os", "fmt", "syscall", "strings", "time", "sync/atomic", "unicode/utf8", "math/bits", "reflect"}

// initOrderModule writes a random module whose packages note, in package
// trace, the order in which their variables are initialized and their init
// functions run. The packages import one another, and the standard library's,
// at random; some have nothing to initialize; their tests are in the
// package, in the external test package or in both, with a TestMain or not.
// It returns the files and the directories of the packages.
func initOrderModule(seed uint64) (files map[string]string, dirs []string) {
	r := rand.New(rand.NewPCG(seed, 0))
	files = map[string]string{
		"trace/trace.go": "package trace\n\nvar Log []string\n\nfunc Add(s string) string { Log = append(Log, s); return s }\n",
	}
	dirs = slices.Clone(initOrderDirs)
	r.Shuffle(len(dirs), func(i, j int) { dirs[i], dirs[j] = dirs[j], dirs[i] })
	dirs = dirs[:6]
	if !slices.Contains(dirs, "q") {
		dirs[r.IntN(len(dirs))] = "q"
	}
	name := func(dir string) string { return strings.ReplaceAll(path.Base(dir), "-", "") }
	imports := func(paths []string) string {
		var b strings.Builder
		b.WriteString("import (\n")
		for _, p := range paths {
			if p == "example.com/m/trace" || p == "os" && len(paths) > 3 || p == "path/filepath" || p == "strings" && len(paths) > 3 || p == "testing" {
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
				deps = append(deps, "example.com/m/"+d)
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
			a += "\t\"example.com/m/trace\"\n)\n\n"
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
				b = "package " + n + "\n\nimport \"example.com/m/trace\"\n\nvar C = trace.Add(\"" + dir + ".C\")\n\nfunc viaB() string { return C[:0] }\n\nfunc init() { trace.Add(\"" + dir + ".init2\") }\n"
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
		dumpImports := []string{"os", "path/filepath", "strings", "testing", "example.com/m/trace"}
		// The external tests import the package, and any other: none
		// imports them.
		xdeps := []string{"example.com/m/" + dir}
		for _, d := range dirs {
			if d != dir && r.IntN(3) == 0 {
				xdeps = append(xdeps, "example.com/m/"+d)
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
			files[dir+"/in_test.go"] = in + "import \"example.com/m/trace\"\n\n" + inVar
			files[dir+"/ex_test.go"] = ex + imports(append(dumpImports, xdeps...)) + exVar + dump
		case 3: // a TestMain in the package
			files[dir+"/in_test.go"] = in + imports(dumpImports) + inVar + dump + testMain
		case 4: // a TestMain in the external tests
			files[dir+"/in_test.go"] = in + "import \"example.com/m/trace\"\n\n" + inVar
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
			if !slices.Contains(added, "example.com/m/"+d+"/_gomutatorhost") || slices.ContainsFunc(added, func(p string) bool { return !strings.HasPrefix(p, "example.com/m/") }) {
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
			files, dirs := initOrderModule(uint64(seed))
			dir := module(t, files)
			// The order is the build's: the binaries are what counts, not
			// the mutants' runs.
			run(t, dir, func(c *Config) { c.Shard, c.Shards = 1, 50 })
			checkInitOrder(t, dir, dirs, "TestDump")
		})
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// TestHostNotAdded: where gomutator cannot add its host without changing
// the order of the packages' initialization, or without taking the place
// of a directory, it says so and runs nothing: an external test package
// that exists and imports neither fmt nor testing (it would wait for the
// host's imports, behind packages it came before), a directory with the
// host's name.
func TestHostNotAdded(t *testing.T) {
	endToEnd(t)
	src := "package p\n\nfunc F(x int) bool { return x == 0 }\n"
	test := "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tt.Error(\"F(1)\")\n\t}\n}\n"
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"imports too little": {map[string]string{"p/x_test.go": "package p_test\n\nimport _ \"os\"\n\nfunc Helper() {}\n"}, "example.com/m/p: its external test package imports neither fmt nor testing"},
		"a directory":        {map[string]string{"p/_gomutatorhost/x.txt": "x\n"}, "_gomutatorhost already exists in "},
	} {
		c.files["p/p.go"], c.files["p/p_test.go"] = src, test
		dir := module(t, c.files)
		_, err := Run(t.Context(), Config{Dir: dir, CacheDir: filepath.Join(dir, ".gomutator"), Jobs: 2})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// An external test package that imports fmt only (examples): the host
	// imports nothing more.
	dir := module(t, map[string]string{
		"p/p.go": src, "p/p_test.go": test,
		"p/x_test.go": "package p_test\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/p\"\n)\n\nfunc ExampleF() {\n\tfmt.Println(p.F(0))\n\t// Output: true\n}\n",
	})
	if m := find(t, run(t, dir, nil), "F", "EqualityOperator", "x != 0"); m.Status != Killed {
		t.Errorf("examples only in the external test package: %+v", m)
	}
	checkInitOrder(t, dir, []string{"p"}, "TestF")
}

// TestHostSortsFirst: the host's path sorts before its external test
// package's, which waits for it, whatever the tested package's path
// (spec/GomutatorSpec/InitOrder.lean, host_kept: the linker takes the
// least path of the packages that wait for none).
func TestHostSortsFirst(t *testing.T) {
	for _, ip := range []string{"p", "example.com/m/p", "example.com/m/p_", "example.com/m/p/", "a.b/c-d", "m/_gomutatorhost"} {
		if host, xtest := ip+"/"+hostDirName, ip+"_test"; host >= xtest {
			t.Errorf("%s is not before %s", host, xtest)
		}
	}
}
