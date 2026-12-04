package engine

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestGoTestFlags: the flags of go test in GOFLAGS (Codex review 23, 6 and
// 7). The engine builds the test binaries with go test -c and starts them
// itself, so what go test would give the tests from GOFLAGS (-v, -short)
// reached none of its runs: a test that returns under testing.Verbose() or
// testing.Short() ran in full, and its mutants were reported killed where
// go test, in the same environment, lets them live. With -cover the binary
// was built from the files as they are, with no mutant, and every mutant
// was reported as not covered.
func TestGoTestFlags(t *testing.T) {
	for _, c := range []struct {
		flags string
		want  string // the arguments, or "!" and a part of the error
	}{
		{"", ""},
		{"-p=2 -mod=mod -tags=a,b -race -trimpath '-ldflags=-X main.v=1 -w'", ""}, // build flags
		{"-p=2 -overlay=/x/o.json", "!-overlay: gomutator builds the packages through an overlay of its own"},
		{"--overlay=o.json -v", "!-overlay: gomutator builds"},
		{"-v", "-test.v=true"},
		{"--v -p=2", "-test.v=true"},
		{"-v=false", "-test.v=false"},
		{"-test.v=1", "-test.v=true"},
		{"-v -v=false", "-test.v=false"}, // the last counts
		{"-short", "-test.short=true"},
		{"-test.short=T -v", "-test.short=true -test.v=true"},
		{"-parallel=3", "-test.parallel=3"},
		{"--test.parallel=1 -short=0", "-test.parallel=1 -test.short=false"},
		// An integer as package flag reads it, given on as go test prints it.
		{"-parallel=010", "-test.parallel=8"},
		{"-parallel=0x2", "-test.parallel=2"},
		{"-parallel=0b11", "-test.parallel=3"},
		{"-parallel=0o17", "-test.parallel=15"},
		{"-parallel=1_0", "-test.parallel=10"},
		{"-parallel=+4", "-test.parallel=4"},
		{"-parallel=08", `!invalid value "08" for -parallel`},
		{"-parallel=2.0", `!invalid value "2.0" for -parallel`},
		{"-parallel=-0x1", `!invalid value "-0x1" for -parallel`},
		{"-parallel=99999999999999999999", `!invalid value "99999999999999999999" for -parallel`},
		{"-count=01 -count=0x1", ""},
		{"-count=010", "!-count=010 is a flag"},
		{"-count=1 -vet=off -failfast=false -run= -timeout=0 -shuffle=off -json=false -cover=false -c=false", ""},
		{"'-v' \"-short\"", "-test.v=true -test.short=true"},
		{"-v=test2json", "!-v=test2json is a flag of go test that gomutator"},
		{"-v=maybe", `!invalid boolean value "maybe" for -v`},
		{"-parallel=0", `!invalid value "0" for -parallel`},
		{"-parallel", "!flag needs an argument: -parallel"},
		{"-run", "!flag needs an argument: -run"},
		{"-cover", "!-cover: with coverage the go command builds the packages from the files in their directories"},
		{"-p=2 -cover=true", "!-cover: with coverage"},
		{"-covermode=atomic", "!-covermode: with coverage"},
		{"-coverpkg=./...", "!-coverpkg: with coverage"},
		{"-coverprofile=c.out", "!-coverprofile: with coverage"},
		{"-test.coverprofile=c.out", "!-coverprofile: with coverage"},
		{"-cover=false -covermode=set", "!-covermode: with coverage"},
		{"-run=TestA", "!-run=TestA is a flag of go test"},
		{"-skip=TestA", "!-skip=TestA is a flag"},
		{"-count=2", "!-count=2 is a flag"},
		{"-count=x", "!-count=x is a flag"},
		{"-cpu=1,2", "!-cpu=1,2 is a flag of go test that gomutator, which starts the test binaries itself, does not follow: the tests would not run as go test runs them; leave it out (-v, -short, -parallel and -count=1 are followed; --test-cpu sets it for the runs)"},
		{"-shuffle=on", "!-shuffle=on is a flag"},
		{"-timeout=30s", "!-timeout=30s is a flag"},
		{"-failfast", "!-failfast=true is a flag"},
		{"-json", "!-json=true is a flag"},
		{"-exec=echo", "!-exec=echo is a flag"},
		{"-bench=.", "!-bench=. is a flag"},
		{"-fuzz=FuzzA", "!-fuzz=FuzzA is a flag"},
		{"-list=.", "!-list=. is a flag"},
		{"-c", "!-c=true is a flag"},
		{"-o=x.test", "!-o=x.test is a flag"},
		{"-cpuprofile=cpu.out", "!-cpuprofile=cpu.out is a flag"},
		{"-fullpath", "!-fullpath=true is a flag"},
		{"-v '-run=a b", "!unterminated ' string"},
	} {
		args, err := goTestFlags(c.flags)
		got := strings.Join(args, " ")
		if err != nil {
			got = "!" + err.Error()
		}
		if msg, isErr := strings.CutPrefix(c.want, "!"); isErr && (err == nil || !strings.Contains(err.Error(), msg)) || !isErr && got != c.want {
			t.Errorf("GOFLAGS=%q: %q, want %q", c.flags, got, c.want)
		}
	}
}

// TestGoTestFlagTables holds the tables against the go command's source,
// which decides what a flag of GOFLAGS is to go test: the flags it gives
// the test binary (passFlagToTest), the ones it registers for itself in the
// init of testflag.go, and the coverage flags. A toolchain with another
// flag fails here before a run follows, or refuses, the wrong ones.
func TestGoTestFlagTables(t *testing.T) {
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(strings.TrimSpace(string(goroot)), "src", "cmd", "go", "internal")
	fset := token.NewFileSet()
	parse := func(rel string) *ast.File {
		f, err := parser.ParseFile(fset, filepath.Join(src, rel), nil, 0)
		if err != nil {
			t.Skipf("the go command's source is not there: %v", err)
		}
		return f
	}
	// passFlagToTest = map[string]bool{"name": true, …}
	forwarded := map[string]bool{}
	ast.Inspect(parse("test/flagdefs.go"), func(n ast.Node) bool {
		if vs, ok := n.(*ast.ValueSpec); ok && vs.Names[0].Name == "passFlagToTest" {
			for _, el := range vs.Values[0].(*ast.CompositeLit).Elts {
				name, _ := strconv.Unquote(el.(*ast.KeyValueExpr).Key.(*ast.BasicLit).Value)
				forwarded[name] = true
			}
		}
		return true
	})
	if !maps.Equal(forwarded, goTestForwarded) || len(forwarded) == 0 {
		t.Errorf("passFlagToTest of the toolchain: %v\ngoTestForwarded: %v", slices.Sorted(maps.Keys(forwarded)), slices.Sorted(maps.Keys(goTestForwarded)))
	}
	// registered returns the flags fn registers on a flag set: the calls
	// X.Flag.T(…) or cf.T(…) with the name as the first string literal, and
	// whether they are boolean (Bool, BoolVar).
	registered := func(f *ast.File, fn string) map[string]bool {
		flags := map[string]bool{}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Name.Name != fn {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !slices.Contains([]string{"Bool", "BoolVar", "Int", "String", "StringVar", "Var", "DurationVar"}, sel.Sel.Name) {
					return true
				}
				at := 0 // Bool(name, …), BoolVar(&v, name, …)
				if strings.HasSuffix(sel.Sel.Name, "Var") {
					at = 1
				}
				// "test."+name, in the loop over passFlagToTest, is no literal.
				if lit, ok := call.Args[at].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					name, _ := strconv.Unquote(lit.Value)
					flags[name] = strings.HasPrefix(sel.Sel.Name, "Bool")
				}
				return true
			})
		}
		return flags
	}
	own := registered(parse("test/testflag.go"), "init")
	cover := registered(parse("work/build.go"), "AddCoverFlags")
	if want := []string{"cover", "covermode", "coverpkg", "coverprofile"}; !slices.Equal(slices.Sorted(maps.Keys(cover)), want) {
		t.Errorf("the coverage flags of the toolchain: %v, want %v", slices.Sorted(maps.Keys(cover)), want)
	}
	maps.Copy(own, cover)
	var all, bools []string
	for name, isBool := range own {
		all = append(all, name)
		if isBool || name == "v" { // -v is a flag.Value with IsBoolFlag
			bools = append(bools, name)
		}
	}
	slices.Sort(all)
	slices.Sort(bools)
	want := slices.Sorted(maps.Keys(goTestForwarded))
	want = append(want, slices.Collect(maps.Keys(goTestOwn))...)
	slices.Sort(want)
	if !slices.Equal(all, want) {
		t.Errorf("the flags go test registers besides the build flags: %v\nthe tables: %v", all, want)
	}
	if got := slices.Sorted(maps.Keys(goTestBool)); !slices.Equal(bools, got) {
		t.Errorf("the boolean ones: %v\ngoTestBool: %v", bools, got)
	}
}

// TestGoTestFlagsOfTheWorkers: the GOFLAGS of --worker-env replaces go
// env's for the tests, and so for the flags the runs follow; a flag of go
// test that differs by worker is refused, like one no run can follow.
func TestGoTestFlagsOfTheWorkers(t *testing.T) {
	for _, c := range []struct {
		goFlags string
		worker  []string
		jobs    int
		want    string
	}{
		{"-v", nil, 4, "[-test.v=true]"},
		{"-v", []string{"A=1"}, 4, "[-test.v=true]"},
		{"-v", []string{"GOFLAGS=-short"}, 4, "[-test.short=true]"},
		{"-v", []string{"GOFLAGS=-tags=w{worker}"}, 4, "[]"},
		{"-v", []string{"GOFLAGS=-short", "GOFLAGS=-p=1"}, 4, "[]"}, // the last counts
		{"", []string{"GOFLAGS=-parallel={worker}"}, 1, `!--worker-env GOFLAGS: invalid value "0" for -parallel`},
		{"", []string{"GOFLAGS=-parallel=1{worker}"}, 1, "[-test.parallel=10]"},
		{"", []string{"GOFLAGS=-parallel=1{worker}"}, 2, "!--worker-env GOFLAGS: the flags of go test must not differ by worker ({worker}): [-test.parallel=10], [-test.parallel=11]"},
		{"-cover", []string{"GOFLAGS=-p=1"}, 2, "!GOFLAGS: -cover: with coverage"}, // the build's
		{"", []string{"GOFLAGS=-cover"}, 2, "!--worker-env GOFLAGS: -cover: with coverage"},
		{"", []string{"GOFLAGS=-run=X"}, 2, "!--worker-env GOFLAGS: -run=X is a flag of go test"},
	} {
		e := &engine{goFlags: c.goFlags, cfg: Config{WorkerEnv: c.worker, Jobs: c.jobs}}
		err := e.setGoTestArgs()
		got := fmt.Sprint(e.goTestArgs)
		if err != nil {
			got = "!" + err.Error()
		}
		if msg, isErr := strings.CutPrefix(c.want, "!"); isErr && (err == nil || !strings.HasPrefix(err.Error(), msg)) || !isErr && got != c.want {
			t.Errorf("GOFLAGS=%q, --worker-env %q, -j %d: %s, want %s", c.goFlags, c.worker, c.jobs, got, c.want)
		}
	}
}

// TestGoTestFlagsRunAsGoTest: with -v or -short in GOFLAGS, the verdicts
// are those of go test in the same environment (A), with no cache (B) and
// with one (C, twice): a test that returns under testing.Verbose() or
// testing.Short() detects nothing there, and its mutant is not killed. The
// flags reach the dry run and the mutant runs alike: where the test that
// returns early is the only one, the mutant has no coverage; where another
// test reaches it without checking, it survives. --short and GOFLAGS'
// -short agree, and -parallel reaches the mutant runs. With a coverage
// flag, or one the runs cannot follow, the run stops before any verdict.
func TestGoTestFlagsRunAsGoTest(t *testing.T) {
	endToEnd(t)
	test := func(cond string) string {
		return "package p\n\nimport (\n\t\"flag\"\n\t\"testing\"\n)\n\nvar _ = flag.Lookup\n\nfunc TestAudit(t *testing.T) {\n\tif " + cond + " {\n\t\treturn\n\t}\n\tif F(1) {\n\t\tt.Fatal(\"F(1) holds\")\n\t}\n}\n"
	}
	const touch = "\nfunc TestTouch(t *testing.T) { F(0) }\n"
	// abc compares go test's verdict on the mutant of F (A, with plainEnv
	// added to the environment) with the engine's: with no cache (B) and
	// with one (C, twice).
	abc := func(t *testing.T, dir string, plainEnv []string, mod func(*Config), want, plain string) {
		t.Helper()
		cacheDir := filepath.Join(t.TempDir(), "cache")
		if plain != "" {
			if a := plainGoTestVerdict(t, dir, "", "p/p.go", "x == 0", "x != 0", nil, plainEnv); a != plain {
				t.Fatalf("go test with GOFLAGS=%s %v: %s, want %s", os.Getenv("GOFLAGS"), plainEnv, a, plain)
			}
		}
		opts := func(noCache bool) func(*Config) {
			return func(c *Config) {
				if mod != nil {
					mod(c)
				}
				if c.NoCache, c.CacheDir = noCache, cacheDir; noCache {
					c.CacheDir = t.TempDir()
				}
			}
		}
		b := find(t, run(t, dir, opts(true)), "F", "EqualityOperator", "x != 0")
		c := find(t, run(t, dir, opts(false)), "F", "EqualityOperator", "x != 0")
		again := find(t, run(t, dir, opts(false)), "F", "EqualityOperator", "x != 0")
		if b.Status != want || c.Status != want || again.Status != want {
			t.Errorf("B=%s/%s C=%s/%s C again=%s/%s, want all %s (go test: %s)", b.Status, b.Reason, c.Status, c.Reason, again.Status, again.Reason, want, plain)
		}
	}
	for _, tc := range []struct {
		name, goFlags, tests string
		short                bool   // --short
		want                 string // the mutant's status in the engine's runs
		plain                string // go test's verdict in the same environment
	}{
		{"verbose", "-p=2 -v", test("testing.Verbose()"), false, NoCoverage, Survived},
		{"verbose_and_touch", "-p=2 -v", test("testing.Verbose()") + touch, false, Survived, Survived},
		{"verbose_off", "-p=2 -v=false", test("testing.Verbose()"), false, Killed, Killed},
		{"not_verbose", "-p=2", test("testing.Verbose()"), false, Killed, Killed},
		{"short", "-p=2 -short", test("testing.Short()"), false, NoCoverage, Survived},
		{"short_and_touch", "-short", test("testing.Short()") + touch, false, Survived, Survived},
		{"short_and_flag", "-p=2 -short", test("testing.Short()") + touch, true, Survived, Survived},
		{"short_off_and_flag", "-short=false", test("testing.Short()") + touch, true, Survived, ""}, // --short counts: no go test to compare with
		// The dry run keeps its -test.parallel=1 (one test at a time, for
		// the record of who reached what); the mutant runs have GOFLAGS'.
		{"parallel", "-parallel=61", test(`p := flag.Lookup("test.parallel").Value.String(); p != "61" && p != "1"`), false, Killed, Killed},
		{"parallel_other", "-parallel=61", test(`flag.Lookup("test.parallel").Value.String() == "61"`) + touch, false, Survived, Survived},
		// A test that goes on only with the value of the other runs: the
		// dry run of a binary whose tests may read the flags has that value
		// too (it found the mutant not covered while it had its own 1).
		{"parallel_only", "-parallel=61", test(`flag.Lookup("test.parallel").Value.String() != "61"`), false, Killed, Killed},
		// The value as package flag reads it: 010 is 8, 0x2 is 2.
		{"parallel_octal", "-parallel=010", test(`flag.Lookup("test.parallel").Value.String() != "8"`), false, Killed, Killed},
		{"parallel_octal_as_decimal", "-parallel=010", test(`flag.Lookup("test.parallel").Value.String() != "10"`), false, NoCoverage, Survived},
		{"parallel_octal_as_decimal_and_touch", "-parallel=010", test(`flag.Lookup("test.parallel").Value.String() != "10"`) + touch, false, Survived, Survived},
		{"parallel_hex", "-parallel=0x2", test(`flag.Lookup("test.parallel").Value.String() != "2"`), false, Killed, Killed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := module(t, map[string]string{
				"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
				"p/p_test.go": tc.tests,
			})
			t.Setenv("GOFLAGS", tc.goFlags)
			abc(t, dir, nil, func(c *Config) { c.Short = tc.short }, tc.want, tc.plain)
		})
	}
	// The value the tests see without the flag (GOMAXPROCS), the one of
	// --worker-env, and a flag read by a package the tests link.
	t.Run("parallel_default", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": test(`flag.Lookup("test.parallel").Value.String() != "2"`),
		})
		t.Setenv("GOFLAGS", "")
		t.Setenv("GOMAXPROCS", "2")
		abc(t, dir, nil, nil, Killed, Killed)
	})
	t.Run("parallel_worker_env", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": test(`flag.Lookup("test.parallel").Value.String() != "61"`),
		})
		t.Setenv("GOFLAGS", "")
		abc(t, dir, []string{"GOFLAGS=-parallel=61"}, func(c *Config) { c.WorkerEnv = []string{"GOFLAGS=-parallel=61"} }, Killed, Killed)
	})
	t.Run("parallel_read_by_a_dependency", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go": "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"h/h.go": "package h\n\nimport \"flag\"\n\nfunc Par() string { return flag.Lookup(\"test.parallel\").Value.String() }\n",
			"p/p_test.go": "package p\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/h\"\n)\n\n" +
				"func TestAudit(t *testing.T) {\n\tif h.Par() != \"61\" {\n\t\treturn\n\t}\n\tif F(1) {\n\t\tt.Fatal(\"F(1) holds\")\n\t}\n}\n",
		})
		t.Setenv("GOFLAGS", "-parallel=61")
		abc(t, dir, nil, func(c *Config) { c.Patterns = []string{"./p"} }, Killed, Killed)
	})
	// The key holds GOFLAGS: a cache made without -v is not one for a run
	// with it.
	t.Run("cache_apart", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": test("testing.Verbose()"),
		})
		cacheDir := filepath.Join(t.TempDir(), "cache")
		for _, step := range []struct{ goFlags, want string }{{"", Killed}, {"-v", NoCoverage}, {"", Killed}} {
			t.Setenv("GOFLAGS", step.goFlags)
			if m := find(t, run(t, dir, func(c *Config) { c.CacheDir = cacheDir }), "F", "EqualityOperator", "x != 0"); m.Status != step.want || m.Reused {
				t.Errorf("GOFLAGS=%q: %s/%s (reused %v), want %s, run", step.goFlags, m.Status, m.Reason, m.Reused, step.want)
			}
		}
	})
	t.Run("stops", func(t *testing.T) {
		dir := module(t, map[string]string{
			"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tt.Fatal(\"F(1) holds\")\n\t}\n}\n",
			"user.json":   "{\"Replace\": {}}\n",
		})
		for _, c := range []struct {
			goFlags string
			worker  []string
			want    string
		}{
			{"-p=2 -cover", nil, "GOFLAGS: -cover: with coverage the go command builds the packages from the files in their directories, not from the overlay that holds the mutants"},
			{"-p=2 -cover -coverpkg=./...", nil, "GOFLAGS: -cover: with coverage"},
			{"-covermode=count", nil, "GOFLAGS: -covermode: with coverage"},
			{"", []string{"GOFLAGS=-cover"}, "--worker-env GOFLAGS: -cover: with coverage"},
			{"-run=TestF", nil, "GOFLAGS: -run=TestF is a flag of go test that gomutator, which starts the test binaries itself, does not follow"},
			// The user's overlay would be replaced by the engine's: the
			// runs would judge the mutants on the files as they are on
			// disk, not on the ones go test builds.
			{"-overlay=" + filepath.Join(dir, "user.json"), nil, "GOFLAGS: -overlay: gomutator builds the packages through an overlay of its own"},
			{"", []string{"GOFLAGS=-overlay=" + filepath.Join(dir, "user.json")}, "--worker-env GOFLAGS: -overlay: gomutator builds"},
		} {
			t.Setenv("GOFLAGS", c.goFlags)
			cache := t.TempDir()
			_, err := Run(t.Context(), Config{Dir: dir, CacheDir: cache, Jobs: 2, WorkerEnv: c.worker})
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Errorf("GOFLAGS=%q, --worker-env %q: %v, want an error that starts with %q", c.goFlags, c.worker, err, c.want)
			}
			if _, statErr := os.Stat(filepath.Join(cache, "snapshot.json")); statErr == nil {
				t.Errorf("GOFLAGS=%q: a snapshot was saved", c.goFlags)
			}
		}
	})
}
