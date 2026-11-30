package engine

import (
	"os"
	"path/filepath"
	"testing"
)

// TestGoModHeader: of go.mod, what applies to every package stays; the
// requirements and replacements count by binary.
func TestGoModHeader(t *testing.T) {
	mod := `module example.com/m

go 1.27.4

toolchain go1.27.4

godebug default=go1.21

godebug (
	panicnil=1
	asynctimerchan=0
)

require (
	example.com/a v1.0.0
	example.com/b v1.2.0 // indirect
)

require example.com/c v0.1.0

replace example.com/a => ../a

exclude example.com/d v1.0.0
`
	want := "module example.com/m\ngo 1.27.4\ntoolchain go1.27.4\ngodebug default=go1.21\ngodebug panicnil=1\ngodebug asynctimerchan=0"
	if got := goModHeader([]byte(mod)); got != want {
		t.Errorf("header:\n%s\nwant:\n%s", got, want)
	}
}

// TestReadHash: what a test read is hashed as it is now: a variable's last
// value, a file's content, a directory's names.
func TestReadHash(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, s string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("f.txt", "x")
	write("d/a", "")
	write("locked", "x")
	if err := os.Chmod(filepath.Join(dir, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	hash := func(env []string, key string) string {
		e := &engine{root: dir, env: env, snap: newSnapshot(), next: newSnapshot()}
		return e.readHash(key)
	}
	env := []string{"A=1", "B=2", "A=3"}
	if got := hash(env, "env:A"); got != hashStrings("3") {
		t.Errorf("env:A = %s, want the hash of its last value", got)
	}
	if hash(env, "env:B") == hash(env, "env:A") || hash(env, "env:C") != "unset" {
		t.Errorf("env:B %s, env:C %s", hash(env, "env:B"), hash(env, "env:C"))
	}
	if hash(nil, "file:missing") != "missing" || hash(nil, "file:locked") != "unreadable" {
		t.Errorf("missing %s, locked %s", hash(nil, "file:missing"), hash(nil, "file:locked"))
	}
	if hash(nil, "file:f.txt") != hash(nil, "file:"+filepath.Join(dir, "f.txt")) {
		t.Error("a path relative to the module root hashes as the absolute one")
	}

	before := map[string]string{}
	for _, k := range []string{"env:A", "file:f.txt", "file:d"} {
		before[k] = hash(env, k)
	}
	e := &engine{root: dir, env: env, snap: newSnapshot(), next: newSnapshot()}
	if e.readsChanged(before) {
		t.Error("nothing changed")
	}
	for _, change := range []func(){
		func() { e.env = []string{"A=4"} },
		func() { write("f.txt", "xy") },
		func() { write("d/b", "") },
	} {
		change()
		e.snap, e.next = newSnapshot(), newSnapshot()
		if !e.readsChanged(before) {
			t.Error("a change not seen")
		}
		for k := range before {
			before[k] = e.readHash(k)
		}
	}
}

// TestTestLogReads: the files and variables a test log names, relative to
// the module root when inside it, without what changes on its own (the
// cache, GOROOT, the module cache, temporary files, the runtime's and the
// workers' variables).
func TestTestLogReads(t *testing.T) {
	root := "/work/m"
	path := filepath.Join(t.TempDir(), "test.log")
	missing := filepath.Join(t.TempDir(), "none")
	t.Setenv("GOTMPDIR", "/gotmp") // after TempDir, which uses it
	e := &engine{root: root, cache: root + "/.gomutator/", goroot: "/goroot", modCache: "/gomod",
		cfg: Config{WorkerEnv: []string{"DB=test_{worker}"}}}
	log := "noise\ngetenv\n# test log\n" +
		"getenv HOME\ngetenv TMPDIR\ngetenv GOTMPDIR\ngetenv TMP\ngetenv TEMP\ngetenv DB\ngetenv GOMUTATOR_MODE\n" +
		"open /gotmp/b001/x\nopen /proc/self/status\nstat /sys/kernel\nopen /etc/../etc/passwd\n" +
		"open testdata/a.json\nstat ../migrations/1.sql\n" +
		"chdir sub\nopen c.txt\nchdir /work/m\nstat go.mod\n" +
		"open /goroot/src/fmt/print.go\nopen /gomod/x@v1/x.go\nopen /work/m/.gomutator/bin/x\n" +
		"open " + filepath.Join(os.TempDir(), "scratch") + "\nopen /dev/null\nopen /etc/hosts\n" +
		"noise\n"
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	got := e.testLogReads(path, "/work/m/pkg")
	want := map[string]bool{"env:HOME": true, "file:pkg/testdata/a.json": true, "file:migrations/1.sql": true,
		"file:pkg/sub/c.txt": true, "file:go.mod": true, "file:/etc/hosts": true, "file:/etc/passwd": true}
	if len(got) != len(want) {
		t.Errorf("reads %v, want %v", got, want)
	}
	for k := range want {
		if !got[k] {
			t.Errorf("no %s in %v", k, got)
		}
	}
	if e.testLogReads(missing, root) != nil {
		t.Error("reads from a missing log")
	}
	// A module in the temporary directory keeps its files, not its cache.
	tmpRoot := filepath.Join(os.TempDir(), "m")
	e = &engine{root: tmpRoot, cache: filepath.Join(tmpRoot, ".gomutator")}
	if err := os.WriteFile(path, []byte("open "+tmpRoot+"/data.txt\nopen "+tmpRoot+"/.gomutator/x\nopen "+os.TempDir()+"/other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := e.testLogReads(path, tmpRoot); len(got) != 1 || !got["file:data.txt"] {
		t.Errorf("module in the temporary directory: %v", got)
	}
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	// Directories not known (empty) skip nothing.
	t.Setenv("GOTMPDIR", "")
	e = &engine{root: root}
	if got := e.testLogReads(path, "/work/m/pkg"); !got["file:/goroot/src/fmt/print.go"] || !got["file:pkg/testdata/a.json"] {
		t.Errorf("with no directories to skip: %v", got)
	}
}
