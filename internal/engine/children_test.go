package engine

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestProcessInputs: a file that only a process the tests start reads
// counts for the verdict, whichever way the process is started and whether
// it links instrumented code (a go run) or not (a script): the verdict of
// a mutant whose runs started one is not reused, and follows the file. The
// tests start the process with the mutant only, so that the dry run sees
// none.
//
// As found (Codex review 23, 3): the process was looked for only where the
// test binary's code imported os/exec and a package could not give the
// runtime the system calls, and then in the test log alone, which names
// the program relative to the directory of the process, and whose files'
// modes can change after: a Killed was reported with the file saying pass.
// And (Codex review 24, 1) a process that is not waited for was in no
// record at all, the system telling of the ones waited for: one read to
// the end of its output and released, one left as it is, one that still
// runs as the tests end.
func TestProcessInputs(t *testing.T) {
	endToEnd(t)
	if runtime.GOOS == "windows" {
		t.Skip("the processes are shell scripts")
	}
	const script = "#!/bin/sh\nread state < state\n[ \"$state\" = kill ]\n"
	test := func(imports, body string) string {
		return "package p\n\nimport (\n\t\"testing\"\n" + imports + ")\n\nfunc TestF(t *testing.T) {\n\tif !F(1) {\n\t\treturn\n\t}\n" + body + "}\n"
	}
	const fn = "func F(x int) bool { return x == 0 }\n"
	const runTool = "\tif exec.Command(\"./tool\").Run() == nil {\n\t\tt.Fatal(\"changed\")\n\t}\n"
	// The processes that are not waited for say what they read on their
	// output, which the test reads to its end.
	const printing = "#!/bin/sh\ncat state\n"
	readTool := func(set, after string) string {
		return "\tc := exec.Command(\"./tool\")\n" + set + "\tout, err := c.StdoutPipe()\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tif err := c.Start(); err != nil {\n\t\tt.Fatal(err)\n\t}\n" +
			"\tb, err := io.ReadAll(out)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n" + after + "\tif string(b) == \"kill\\n\" {\n\t\tt.Fatal(\"changed\")\n\t}\n"
	}
	files := map[string]string{
		// Released, in another directory and with a ProcAttr.Sys (os does
		// not look at the directory then), a file of its name here.
		"release/p.go": "package p\n\n" + fn, "release/tool": "not a program\n", "release/sub/tool": printing,
		"release/p_test.go": test("\t\"io\"\n\t\"os/exec\"\n\t\"syscall\"\n", readTool("\tc.Dir, c.SysProcAttr = \"sub\", &syscall.SysProcAttr{}\n", "\tif err := c.Process.Release(); err != nil {\n\t\tt.Fatal(err)\n\t}\n")),
		// Neither waited for nor released.
		"nowait/p.go": "package p\n\n" + fn, "nowait/tool": printing,
		"nowait/p_test.go": test("\t\"io\"\n\t\"os/exec\"\n", readTool("", "")),
		// Still running as the test binary ends.
		"running/p.go": "package p\n\n" + fn, "running/tool": printing + "exec >/dev/null\nsleep 2\n",
		"running/p_test.go": test("\t\"io\"\n\t\"os/exec\"\n", readTool("", "")),
		// os.StartProcess, without os/exec.
		"direct/p.go": "package p\n\n" + fn, "direct/tool": script,
		"direct/p_test.go": test("\t\"os\"\n", "\tp, err := os.StartProcess(\"./tool\", []string{\"tool\"}, &os.ProcAttr{})\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n"+
			"\tif s, err := p.Wait(); err != nil || s.Success() {\n\t\tt.Fatal(\"changed\", err)\n\t}\n"),
		// A program of another directory, with a file of its name here
		// that cannot be executed.
		"dir/p.go": "package p\n\n" + fn, "dir/tool": "not a program\n", "dir/sub/tool": script,
		"dir/p_test.go": test("\t\"os/exec\"\n", "\tc := exec.Command(\"./tool\")\n\tc.Dir = \"sub\"\n\tif c.Run() == nil {\n\t\tt.Fatal(\"changed\")\n\t}\n"),
		// A program that can be executed only while it runs.
		"chmod/p.go": "package p\n\n" + fn, "chmod/tool": script,
		"chmod/p_test.go": test("\t\"os\"\n\t\"os/exec\"\n", "\tif err := os.Chmod(\"tool\", 0o755); err != nil {\n\t\tt.Fatal(err)\n\t}\n"+
			"\terr := exec.Command(\"./tool\").Run()\n\tif e := os.Chmod(\"tool\", 0o644); e != nil {\n\t\tt.Fatal(e)\n\t}\n\tif err == nil {\n\t\tt.Fatal(\"changed\")\n\t}\n"),
		"plain/p.go": "package p\n\n" + fn, "plain/tool": script,
		"plain/p_test.go": test("\t\"os/exec\"\n", runTool),
		// A command of testdata, which links the package and has no call
		// of Sys, started without os/exec.
		"gorun/p.go": "package p\n\n" + fn,
		"gorun/testdata/app/main.go": "package main\n\nimport (\n\t\"os\"\n\n\t\"example.com/m/gorun\"\n)\n\n" +
			"func main() {\n\tb, err := os.ReadFile(\"state\")\n\tif err != nil {\n\t\tos.Exit(3)\n\t}\n\tif p.F(1) && string(b) == \"kill\\n\" {\n\t\tos.Exit(7)\n\t}\n}\n",
		"gorun/p_test.go": test("\t\"os\"\n\t\"path/filepath\"\n\t\"runtime\"\n", "\tp, err := os.StartProcess(filepath.Join(runtime.GOROOT(), \"bin\", \"go\"), []string{\"go\", \"run\", \"./testdata/app\"}, &os.ProcAttr{Files: []*os.File{os.Stdin, os.Stdout, os.Stderr}})\n"+
			"\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tif s, err := p.Wait(); err != nil || !s.Success() {\n\t\tt.Fatal(\"changed\", err)\n\t}\n"),
	}
	states := map[string]string{"direct": "direct/state", "dir": "dir/sub/state", "chmod": "chmod/state", "plain": "plain/state", "gorun": "gorun/state",
		"release": "release/sub/state", "nowait": "nowait/state", "running": "running/state"}
	for _, state := range states {
		files[state] = "kill\n"
	}
	dir := module(t, files)
	// Every instrumented package gives the runtime the system calls, in a
	// module of its own: a command built from them says that it ran, a
	// script says nothing all the same.
	withSys := module(t, map[string]string{
		"withsys/p.go": "package p\n\nimport _ \"fmt\"\n\n" + fn, "withsys/tool": script, "withsys/state": "kill\n",
		"withsys/p_test.go": test("\t\"os/exec\"\n", runTool),
	})
	if err := os.Chmod(filepath.Join(withSys, "withsys", "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"direct/tool", "dir/sub/tool", "plain/tool", "release/sub/tool", "nowait/tool", "running/tool"} {
		if err := os.Chmod(filepath.Join(dir, tool), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct{ state, want string }{{"kill", Killed}, {"pass", Survived}, {"kill", Killed}} {
		for _, state := range states {
			if err := os.WriteFile(filepath.Join(dir, state), []byte(step.state+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(withSys, "withsys", "state"), []byte(step.state+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res := run(t, dir, func(c *Config) { c.Serial = []string{"./chmod"} })
		res.Mutants = append(res.Mutants, run(t, withSys, nil).Mutants...)
		for _, pkg := range append(slices.Collect(maps.Keys(states)), "withsys") {
			found := false
			for _, m := range res.Mutants {
				if strings.HasPrefix(m.File, pkg+"/") && m.Mutator == "EqualityOperator" && m.Replacement == "x != 0" {
					found = true
					if m.Status != step.want {
						t.Errorf("%s, the process reads %q: %s/%s (reused %v), want %s", pkg, step.state, m.Status, m.Reason, m.Reused, step.want)
					}
				}
			}
			if !found {
				t.Errorf("%s: no mutant x != 0", pkg)
			}
		}
	}
}

// TestQuietProcessNotWaitedFor: a mutant that only a command of testdata
// reaches, which records nothing (no call of Sys in what it links), is
// killed by the test that reads what the command prints, whoever waits for
// the command: the test itself, nobody (released), or another test of the
// binary, a parallel one that waits for any process.
//
// As found (Codex review 24, 1 and 8): the system tells of a process as it
// is waited for. One never waited for was in no record, and the mutant
// was NoCoverage; one another test waited for marked that test alone,
// which ran for the mutant and passed: Survived, where go test fails.
func TestQuietProcessNotWaitedFor(t *testing.T) {
	endToEnd(t)
	if runtime.GOOS == "windows" {
		t.Skip("syscall.Wait4")
	}
	reader := func(after, more string) string {
		return "package p\n\nimport (\n\t\"io\"\n\t\"os/exec\"\n\t\"syscall\"\n\t\"testing\"\n)\n\nvar _ syscall.WaitStatus\n\n" +
			"func TestReader(t *testing.T) {\n\tc := exec.Command(\"go\", \"run\", \"./testdata/app\")\n\tout, err := c.StdoutPipe()\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n" +
			"\tif err := c.Start(); err != nil {\n\t\tt.Fatal(err)\n\t}\n\tb, err := io.ReadAll(out)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n" + after +
			"\tif string(b) != \"false\\n\" {\n\t\tt.Fatalf(\"printed %q\", b)\n\t}\n}\n" + more
	}
	kinds := map[string]string{
		"waited":   reader("\tif err := c.Wait(); err != nil {\n\t\tt.Fatal(err)\n\t}\n", ""),
		"released": reader("\tif err := c.Process.Release(); err != nil {\n\t\tt.Fatal(err)\n\t}\n", ""),
		"reaped":   reader("", "\nfunc TestReap(t *testing.T) {\n\tt.Parallel()\n\tvar s syscall.WaitStatus\n\t_, _ = syscall.Wait4(-1, &s, 0, nil)\n}\n"),
	}
	files := map[string]string{}
	for kind, test := range kinds {
		files[kind+"/lib/lib.go"] = "package lib\n\nfunc F(x int) bool { return x == 0 }\n"
		files[kind+"/p/p.go"] = "package p\n"
		files[kind+"/p/p_test.go"] = test
		files[kind+"/p/testdata/app/main.go"] = "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/" + kind + "/lib\"\n)\n\nfunc main() { fmt.Println(lib.F(1)) }\n"
	}
	dir := module(t, files)
	for _, step := range []string{"first run", "with the cache"} {
		res := run(t, dir, nil)
		for kind := range kinds {
			found := false
			for _, m := range res.Mutants {
				if m.File == kind+"/lib/lib.go" && m.Mutator == "EqualityOperator" && m.Replacement == "x != 0" {
					found = true
					if want := "example.com/m/" + kind + "/p#TestReader"; m.Status != Killed || !slices.Equal(m.KilledBy, []string{want}) {
						t.Errorf("%s, %s: %s/%s, killed by %v, want %s", step, kind, m.Status, m.Reason, m.KilledBy, want)
					}
				}
			}
			if !found {
				t.Errorf("%s, %s: no mutant x != 0", step, kind)
			}
		}
	}
}

// TestCommandKinds: a mutant that only a command the tests run reaches is
// killed by the test that runs it, whatever the command: the module's
// commands are given the call that lets them record (Sys), in a file that
// is their first, and where one cannot be, the tests that started a process
// run for the mutants of the packages concerned.
//
// As found (Codex review 23, 8), each of these was NoCoverage: a command
// with a file of the name gomutator's file had; one whose only Go file
// imports "C"; one that ends the process as its variables are initialized,
// before the call, then in its last file; one with tests and no syscall
// among its dependencies, given among the patterns; and one started as the
// test binary's packages are initialized, before any of them had marked the
// environment for it.
func TestCommandKinds(t *testing.T) {
	endToEnd(t)
	prog := func(more, call string) string {
		return "package main\n\n" + more + "import (\n\t\"fmt\"\n\n\t\"zz.example/m/lib\"\n)\n\nfunc main() { fmt.Print(lib." + call + "()) }\n"
	}
	goRun := func(name, pkg, want string) string {
		return "func " + name + "(t *testing.T) {\n\tout, err := exec.Command(\"go\", \"run\", \"" + pkg + "\").CombinedOutput()\n\tif err != nil || string(out) != \"" + want + "\" {\n\t\tt.Fatalf(\"%v: %s\", err, out)\n\t}\n}\n\n"
	}
	files := map[string]string{
		"lib/lib.go": "package lib\n\nfunc Collide() int { return 11 }\n\nfunc Cgo() int { return 22 }\n\nfunc Early() int { return 33 }\n\nfunc Tested() int { return 44 }\n\nfunc Boot() int { return 55 }\n",
		// Files of the names gomutator's own has, or had.
		"cmd/collide/main.go":             prog("", "Collide"),
		"cmd/collide/zz_gomutator_sys.go": "//go:build ignore\n\npackage main\n",
		"cmd/collide/0!gomutator_sys.go":  "//go:build ignore\n\npackage main\n",
		"cmd/collide/0!gomutator.go":      "//go:build ignore\n\npackage main\n",
		// The process ends as the command's variables are initialized.
		"cmd/early/a.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\n\t\"zz.example/m/lib\"\n)\n\nvar _ = func() int {\n\tfmt.Print(lib.Early())\n\tos.Exit(0)\n\treturn 0\n}()\n",
		"cmd/early/z.go": "package main\n\nfunc main() {}\n",
		// No syscall among its dependencies, and tests: no call of Sys.
		"cmd/tested/main.go":      "package main\n\nimport \"zz.example/m/lib\"\n\nfunc main() { print(lib.Tested()) }\n",
		"cmd/tested/main_test.go": "package main\n\nimport \"testing\"\n\nfunc TestNothing(t *testing.T) {}\n",
		// Started as the test binary's packages are initialized, by one of
		// another module, which no instrumented package comes before.
		"cmd/boot/main.go": prog("", "Boot"),
		"bootmod/go.mod":   "module example.com/boot\n\ngo 1.27\n",
		"bootmod/boot.go": "package boot\n\nimport \"os/exec\"\n\nvar Out = func() string {\n\tout, err := exec.Command(\"go\", \"run\", \"../cmd/boot\").CombinedOutput()\n" +
			"\tif err != nil {\n\t\treturn err.Error() + string(out)\n\t}\n\treturn string(out)\n}()\n",
	}
	tests := goRun("TestCollide", "../cmd/collide", "11") + goRun("TestEarly", "../cmd/early", "33") + goRun("TestTested", "../cmd/tested", "44") +
		"func TestBoot(t *testing.T) {\n\tif boot.Out != \"55\" {\n\t\tt.Fatal(boot.Out)\n\t}\n}\n\n"
	want := map[string]string{"Collide": "12", "Early": "34", "Tested": "45", "Boot": "56"}
	if os.Getenv("CGO_ENABLED") != "0" {
		files["cmd/cgo/main.go"] = prog("import \"C\"\n\n", "Cgo")
		tests += goRun("TestCgo", "../cmd/cgo", "22")
		want["Cgo"] = "23"
	}
	files["integration/integration_test.go"] = "package integration\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n\n\t\"example.com/boot\"\n)\n\n" + tests
	dir := module(t, files)
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	// The module's path sorts after the standard library's, so that its
	// packages, the host among them, are initialized after the other
	// module's, as the linker orders them.
	mod = []byte(strings.Replace(string(mod), "module example.com/m\n", "module zz.example/m\n", 1) + "\nrequire example.com/boot v0.0.0\n\nreplace example.com/boot => ./bootmod\n")
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), mod, 0o644); err != nil {
		t.Fatal(err)
	}
	res := run(t, dir, func(c *Config) { c.Patterns = []string{"./lib", "./integration", "./cmd/tested"} })
	for fn, repl := range want {
		if m := find(t, res, fn, "NumberLiteral", repl); m.Status != Killed || len(m.KilledBy) != 1 || m.KilledBy[0] != "zz.example/m/integration#Test"+fn {
			t.Errorf("%s, which only the command reaches: %s/%s, killed by %v", fn, m.Status, m.Reason, m.KilledBy)
		}
	}
	for _, w := range res.Warnings {
		t.Errorf("warning: %s", w)
	}
}

// TestSysInEveryBuild: a package gets the call that gives the runtime the
// system calls, which imports syscall, only if it depends on syscall in
// every build. The tests' command is built with a tag that leaves out the
// file that made x depend on syscall: x is initialized before y there, as
// its name sorts, and stays so under gomutator; the mutant only the command
// reaches is killed by the test that started a process. Where every build
// has the file, x has the call, in the parent's build and the command's.
//
// As found (Codex review 24, 3): x had the call because syscall was among
// its dependencies in the build gomutator saw; the command's build then got
// the dependency from the call alone, initialized y first, and a test that
// passes under go test failed (a baseline failure here; with a test that
// tolerates the order, Killed where go test has Survived).
func TestSysInEveryBuild(t *testing.T) {
	endToEnd(t)
	for name, c := range map[string]struct {
		head  string // of the file of x that imports syscall
		order string // of the initialization in the command the tests build with the tag
		sys   bool
	}{
		"a tag leaves the import out":   {"//go:build !alternate\n\n", "XY", false},
		"every build has the import":    {"", "YX", true},
		"old constraint, another build": {"// +build !alternate\n\n", "XY", false},
	} {
		dir := module(t, map[string]string{
			"a/a.go":       "package a\n\nvar S string\n",
			"x/default.go": c.head + "package x\n\nimport _ \"syscall\"\n",
			"x/x.go":       "package x\n\nimport \"example.com/m/a\"\n\nfunc init() { a.S += \"X\" }\n\nfunc F(x int) bool { return x == 0 }\n",
			"y/y.go":       "package y\n\nimport \"example.com/m/a\"\n\nfunc init() { a.S += \"Y\" }\n",
			"app/main.go":  "package main\n\nimport (\n\t\"example.com/m/a\"\n\t\"example.com/m/x\"\n\t_ \"example.com/m/y\"\n)\n\nfunc main() { println(a.S, x.F(1)) }\n",
			"p/p.go":       "package p\n",
			"p/p_test.go": "package p\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestF(t *testing.T) {\n\tout, err := exec.Command(\"go\", \"run\", \"-tags=alternate\", \"../app\").CombinedOutput()\n" +
				"\tif err != nil || string(out) != \"" + c.order + " false\\n\" {\n\t\tt.Fatalf(\"%v: %s\", err, out)\n\t}\n}\n",
		})
		res := run(t, dir, nil)
		if m := find(t, res, "F", "EqualityOperator", "x != 0"); m.Status != Killed || len(m.KilledBy) != 1 || m.KilledBy[0] != "example.com/m/p#TestF" {
			t.Errorf("%s: %s/%s, killed by %v", name, m.Status, m.Reason, m.KilledBy)
		}
		overlay, err := os.ReadFile(filepath.Join(dir, ".gomutator", "overlay.json"))
		if err != nil {
			t.Fatal(err)
		}
		var ov struct{ Replace map[string]string }
		if err := json.Unmarshal(overlay, &ov); err != nil {
			t.Fatal(err)
		}
		got := slices.ContainsFunc(slices.Collect(maps.Values(ov.Replace)), func(v string) bool {
			return strings.HasSuffix(filepath.ToSlash(v), "/x/0!gomutator_sys.go")
		})
		if got != c.sys {
			t.Errorf("%s: x has the call of Sys: %v, want %v", name, got, c.sys)
		}
	}
}

// TestTestFilesDeclareUniverseNames: a package whose test files declare,
// for the package, a name of the universe is mutated as far as the name
// does not matter: the test file's function is not called by gomutator's
// code, and the functions of the package that use the name, which the
// instrumentation read as Go declares it, are left as they are, with a
// warning. A name the instrumentation may add (nil, a type) leaves the
// whole package as it is, and no mutant has a name its function lacks (max
// for min).
//
// As found (Codex review 23, 4): the call that gives the runtime the system
// calls had len, bool and nil in a function literal, and ran the len of a
// test file, whose effect the test saw: Killed, where go test passes.
func TestTestFilesDeclareUniverseNames(t *testing.T) {
	endToEnd(t)
	const fn = "func F(x int) bool { return x == 0 }\n"
	dir := module(t, map[string]string{
		"side/p.go": "package p\n\nimport _ \"fmt\"\n\n" + fn,
		"side/p_test.go": "package p\n\nimport \"testing\"\n\nvar Seen bool\n\nfunc len(b []byte) int {\n\tSeen = true\n\tn := 0\n\tfor range b {\n\t\tn++\n\t}\n\treturn n\n}\n\n" +
			"func TestF(t *testing.T) {\n\tif F(1) && Seen {\n\t\tt.Fatal(\"gomutator's code has called len\")\n\t}\n\tif len([]byte(\"ab\")) != 2 {\n\t\tt.Fatal(\"len\")\n\t}\n}\n",
		// The instrumentation may add nil.
		"added/p.go":      "package p\n\nimport _ \"fmt\"\n\n" + fn,
		"added/p_test.go": "package p\n\nimport \"testing\"\n\nvar nil = 1\n\nfunc TestF(t *testing.T) {\n\tif F(1) {\n\t\tt.Fatal(nil)\n\t}\n}\n",
		// The package's code uses cap, which is the test file's in the test
		// binary: Empty and the variable are left, F is not.
		"used/p.go": "package p\n\nvar Room = cap(make([]int, 2)) + 1\n\nfunc Empty(xs []int) bool { return cap(xs) == 0 }\n\n" + fn,
		"used/p_test.go": "package p\n\nimport \"testing\"\n\nfunc cap(xs []int) int { return 0 }\n\n" +
			"func TestF(t *testing.T) {\n\tif !Empty(make([]int, 1)) || Room != 1 || F(1) {\n\t\tt.Fatal(\"the package's cap\", Room)\n\t}\n}\n",
		// The package's code uses min, whose mutant is max: the test file's
		// in the test binary, which no mutant may have. Low is mutated.
		"other/p.go": "package p\n\nfunc Low(a, b int) int { return min(a, b) + 1 }\n\n" + fn,
		"other/p_test.go": "package p\n\nimport \"testing\"\n\nfunc max() int { return 9 }\n\n" +
			"func TestF(t *testing.T) {\n\tif Low(1, 2) != 2 || F(1) || max() != 9 {\n\t\tt.Fatal(\"Low\")\n\t}\n}\n",
	})
	res := run(t, dir, nil)
	want := map[string]string{"side": Survived, "used": Killed, "other": Killed}
	low := false
	for _, m := range res.Mutants {
		pkg, _, _ := strings.Cut(m.File, "/")
		low = low || pkg == "other" && m.Func == "Low"
		switch {
		case pkg == "added":
			t.Errorf("added is mutated: %s %s", m.Mutator, m.Replacement)
		case pkg == "other" && strings.Contains(m.Replacement, "max"):
			t.Errorf("other: a mutant has max, the test file's: %s %s", m.Mutator, m.Replacement)
		case pkg == "used" && m.Func != "F":
			t.Errorf("used: %s, whose code uses cap, is mutated: %s %s", m.Func, m.Mutator, m.Replacement)
		case m.Mutator == "EqualityOperator" && m.Replacement == "x != 0":
			if m.Status != want[pkg] {
				t.Errorf("%s, x != 0: %s/%s, want %s (as go test)", pkg, m.Status, m.Reason, want[pkg])
			}
			delete(want, pkg)
		}
	}
	if len(want) != 0 {
		t.Errorf("no mutant x != 0 in %v", want)
	}
	if !low {
		t.Error("other: Low, whose code uses no name the test files declare, is not mutated")
	}
	if len(res.Warnings) != 2 {
		t.Errorf("warnings %q", res.Warnings)
	}
	for _, w := range []string{
		"example.com/m/added: not mutated: its test files, or files of it that another build has, declare nil,",
		"example.com/m/used: its test files, or files of it that another build has, declare cap: the functions and variables whose code uses it are not mutated",
	} {
		if !slices.ContainsFunc(res.Warnings, func(got string) bool { return strings.HasPrefix(got, w) }) {
			t.Errorf("no warning %q in %q", w, res.Warnings)
		}
	}
	// A run that instruments another package only says the same of used.
	if err := os.WriteFile(filepath.Join(dir, "side", "p.go"), []byte("package p\n\nimport _ \"fmt\"\n\n"+fn+"\nfunc G(x int) bool { return x == 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if again := run(t, dir, nil); !slices.Equal(again.Warnings, res.Warnings) {
		t.Errorf("warnings of the next run %q, of the first %q", again.Warnings, res.Warnings)
	}
	// The names are the test files': without its cap, used is mutated as
	// the others, and with it back, as before.
	const withCap = "package p\n\nimport \"testing\"\n\nfunc cap(xs []int) int { return 0 }\n\n" +
		"func TestF(t *testing.T) {\n\tif !Empty(make([]int, 1)) || Room != 1 || F(1) {\n\t\tt.Fatal(\"the package's cap\", Room)\n\t}\n}\n"
	for _, c := range []struct {
		test     string
		warnings int
		empty    bool // Empty is mutated
	}{
		{"package p\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\tif Empty(make([]int, 1)) || Room != 3 || F(1) {\n\t\tt.Fatal(\"Go's cap\", Room)\n\t}\n}\n", 1, true},
		{withCap, 2, false},
	} {
		if err := os.WriteFile(filepath.Join(dir, "used", "p_test.go"), []byte(c.test), 0o644); err != nil {
			t.Fatal(err)
		}
		res := run(t, dir, nil)
		empty := slices.ContainsFunc(res.Mutants, func(m *MutantResult) bool { return strings.HasPrefix(m.File, "used/") && m.Func == "Empty" })
		if empty != c.empty || len(res.Warnings) != c.warnings {
			t.Errorf("the test file with cap (%v): Empty mutated %v; warnings %q", !c.empty, empty, res.Warnings)
		}
	}
}

// TestSamePIDExec covers Review 24 #9: when a test replaces its own process
// image via syscall.Exec (keeping the same PID and PPID), the second image
// sees the existing .live marker and marks the dry run replaced/partial (and
// mutant runs ImageMark/Blind) so the first image's coverage is never lost.
func TestSamePIDExec(t *testing.T) {
	endToEnd(t)
	if runtime.GOOS == "windows" {
		t.Skip("syscall.Exec is Unix-only")
	}
	dir := module(t, map[string]string{
		"p/p.go": "package p\n\nfunc F(x int) bool { return x == 0 }\n",
		"p/p_test.go": `package p

import (
	"os"
	"syscall"
	"testing"
)

func TestExecSelf(t *testing.T) {
	if os.Getenv("R24_SECOND") == "1" {
		return
	}
	if F(1) {
		t.Fatal("detected before exec")
	}
	env := append(os.Environ(), "R24_SECOND=1")
	if err := syscall.Exec(os.Args[0], os.Args, env); err != nil {
		t.Fatal(err)
	}
}
`,
	})
	cacheDir := filepath.Join(t.TempDir(), "cache")
	for _, step := range []string{"first", "repeat"} {
		r := run(t, dir, func(c *Config) { c.CacheDir = cacheDir })
		m := find(t, r, "F", "EqualityOperator", "x != 0")
		if m.Status != Killed {
			t.Errorf("%s: status=%s, want Killed", step, m.Status)
		}
		if m.Reused {
			t.Errorf("%s: unexpectedly Reused=true after syscall.Exec", step)
		}
		if !slices.ContainsFunc(r.Warnings, func(w string) bool { return strings.Contains(w, "syscall.Exec") }) {
			t.Errorf("%s: missing syscall.Exec warning in %q", step, r.Warnings)
		}
	}
}

// TestPreHostInitExec covers Review 25 #2: when a dependency package's init()
// runs before host.install() and replaces the process image via syscall.Exec
// after checking a mutated function, creating Live() in SysWith ensures the
// second image still detects the image replacement and reports Killed rather
// than NoCoverage.
func TestPreHostInitExec(t *testing.T) {
	endToEnd(t)
	if runtime.GOOS == "windows" {
		t.Skip("syscall.Exec is Unix-only")
	}
	dir := module(t, map[string]string{
		"a/p.go": `package a

import (
	"os"
	"syscall"
)

func F(x int) bool { return x == 0 }

func init() {
	switch os.Getenv("R25_AGAIN") {
	case "1":
		return
	}
	if F(1) {
		os.Exit(1)
	}
	panic(syscall.Exec(os.Args[0], os.Args, append(os.Environ(), "R25_AGAIN=1")))
}
`,
		"p/p.go":      "package p\n\nimport _ \"example.com/m/a\"\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n",
	})
	cacheDir := filepath.Join(t.TempDir(), "cache")
	for _, step := range []string{"seed", "repeat"} {
		r := run(t, dir, func(c *Config) {
			c.CacheDir = cacheDir
			c.Patterns = []string{"./a", "./p"}
			c.ExcludeMutators = []string{"StringLiteral", "BlockStatement", "CallStatement", "ConditionalExpression", "BooleanLiteral", "NumberLiteral"}
		})
		if m := find(t, r, "F", "EqualityOperator", "x != 0"); m.Status != Killed {
			t.Errorf("%s: status=%s, want Killed", step, m.Status)
		}
	}
}

// TestGoRunSingleMainFile covers Review 26 #1: when a test invokes an
// instrumented package main via `go run ../cmd/tool/main.go` (file-list mode,
// omitting sibling files), main.go must compile and run cleanly instead of
// failing with an undefined file-var symbol and falsely reporting Killed.
func TestGoRunSingleMainFile(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"cmd/tool/main.go": `package main

import "fmt"

func F(x int) bool { return x == 0 }

func main() {
	if F(1) {
		fmt.Println("changed")
		return
	}
	fmt.Println("ok")
}
`,
		"p/p.go": "package p\n\nfunc G(x int) bool { return x == 0 }\n",
		"p/p_test.go": `package p

import (
	"os/exec"
	"strings"
	"testing"
)

func TestSingleFileRun(t *testing.T) {
	if G(1) {
		out, err := exec.Command("go", "run", "../cmd/tool/main.go").CombinedOutput()
		if err != nil {
			t.Fatalf("go run main.go failed: %v\n%s", err, out)
		}
	}
}

func TestMainMutantKilled(t *testing.T) {
	out, err := exec.Command("go", "run", "../cmd/tool/main.go").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("go run main.go: %v\n%s", err, out)
	}
}
`,
	})
	cacheDir := filepath.Join(t.TempDir(), "cache")
	for _, tc := range []struct {
		name    string
		noCache bool
		cache   string
	}{
		{"no_cache", true, t.TempDir()},
		{"cache_1", false, cacheDir},
		{"cache_2", false, cacheDir},
	} {
		r := run(t, dir, func(c *Config) {
			c.NoCache = tc.noCache
			c.CacheDir = tc.cache
			c.Patterns = []string{"./cmd/tool", "./p"}
		})
		// G(1) triggers `go run ../cmd/tool/main.go` which succeeds -> Survived!
		if m := find(t, r, "G", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("%s: G status=%s, want Survived", tc.name, m.Status)
		}
		// F(1) in cmd/tool/main.go changes stdout from "ok" to "changed" -> Killed
		// AND must be recorded as reached (CoveredBy non-empty, Review 27 #2)!
		if m := find(t, r, "F", "EqualityOperator", "x != 0"); m.Status != Killed || len(m.CoveredBy) == 0 {
			t.Errorf("%s: F status=%s coveredBy=%v, want Killed with coverage", tc.name, m.Status, m.CoveredBy)
		}
	}
}

// TestMainInitOrderKept covers Review 27 #1: instrumenting package main
// (single-file or multi-file) must preserve package variable initialization
// order identically to plain `go test`.
func TestMainInitOrderKept(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"cmd/tool/a.go": `package main

var Seen string

func mark(s string) string { Seen += s; return s }

var A = mark(first())
var B = mark("B")

func F(x int) bool { return x == 0 }

func main() {}
`,
		"cmd/tool/b.go": "package main\n\nfunc first() string { return \"A\" }\n",
		"cmd/tool/a_test.go": `package main

import "testing"

func TestOrder(t *testing.T) {
	if Seen != "AB" {
		t.Fatalf("baseline init order = %q, want AB", Seen)
	}
	if F(1) && Seen != "AB" {
		t.Fatal("init order reversed under mutation")
	}
}
`,
	})
	cacheDir := filepath.Join(t.TempDir(), "cache")
	for _, tc := range []struct {
		name    string
		noCache bool
		cache   string
	}{
		{"no_cache", true, t.TempDir()},
		{"cache_1", false, cacheDir},
		{"cache_2", false, cacheDir},
	} {
		r := run(t, dir, func(c *Config) {
			c.NoCache = tc.noCache
			c.CacheDir = tc.cache
			c.Patterns = []string{"./cmd/tool"}
		})
		if m := find(t, r, "F", "EqualityOperator", "x != 0"); m.Status != Survived {
			t.Errorf("%s: F status=%s, want Survived", tc.name, m.Status)
		}
	}
}

// TestChildWithoutEnvStops covers Review 24 #10: when a test builds a command
// that links an instrumented package calling Sys and runs it with cmd.Env
// stripped of GOMUTATOR_* variables, the engine stops with a clear error
// instead of silently letting the mutant survive.
func TestChildWithoutEnvStops(t *testing.T) {
	endToEnd(t)
	dir := module(t, map[string]string{
		"lib/f.go": "package lib\n\nimport _ \"os\"\n\nfunc F(x int) bool { return x == 0 }\n",
		"app/main.go": `package main

import (
	"fmt"
	"os"

	"example.com/m/lib"
)

func main() {
	if lib.F(1) {
		fmt.Fprintln(os.Stderr, "mutated")
		os.Exit(1)
	}
}
`,
		"p/p_test.go": `package p

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCleanEnv(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "app")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, "../app").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.Command(bin)
	cmd.Env = []string{}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
}
`,
	})
	_, err := Run(t.Context(), Config{Dir: dir, CacheDir: t.TempDir(), Jobs: 1})
	if err == nil || !strings.Contains(err.Error(), "GOMUTATOR_*") {
		t.Fatalf("err=%v, want error explaining missing GOMUTATOR_* environment variables", err)
	}
}
