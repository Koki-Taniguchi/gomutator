package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
// value, a file's content, a directory's names and their kinds.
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
	write("e/a", "")
	write("locked", "x")
	if err := os.Chmod(filepath.Join(dir, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(dir, "locked"), 0o644)
		_ = os.Chmod(filepath.Join(dir, "f.txt"), 0o644)
		_ = os.Chmod(filepath.Join(dir, "e"), 0o755)
		_ = os.Chmod(filepath.Join(dir, ".data"), 0o755)
	})
	_, lockErr := os.ReadFile(filepath.Join(dir, "locked"))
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
	if hash(nil, "file:missing") != "missing" {
		t.Errorf("missing %s", hash(nil, "file:missing"))
	}
	if lockErr != nil && !strings.HasPrefix(hash(nil, "file:locked"), "unreadable ") {
		t.Errorf("locked %s", hash(nil, "file:locked"))
	}
	if hash(nil, "file:f.txt") != hash(nil, "file:"+filepath.Join(dir, "f.txt")) {
		t.Error("a path relative to the module root hashes as the absolute one")
	}
	// A stat sees the kind and the permissions: of a directory those alone,
	// not its entries nor its times; of a file its content too; of a link
	// the link too.
	changes := func(key string, change func()) bool {
		t.Helper()
		before := hash(nil, key)
		change()
		return hash(nil, key) != before
	}
	chmod := func(rel string, m os.FileMode) func() {
		return func() {
			if err := os.Chmod(filepath.Join(dir, rel), m); err != nil {
				t.Fatal(err)
			}
		}
	}
	if changes("stat:d", func() { write("d/c", "") }) || (runtime.GOOS != "windows" && !changes("stat:d", chmod("d", 0o700))) {
		t.Error("stat of a directory: its entries count, or its permissions do not")
	}
	if !changes("stat:f.txt", func() { write("f.txt", "y") }) || !changes("stat:f.txt", chmod("f.txt", 0o444)) || hash(nil, "stat:none") != "missing" {
		t.Error("stat of a file: its content or permissions do not count")
	}
	chmod("f.txt", 0o644)()
	// An open of a directory (os.ReadDir) sees its entries' kinds, and
	// whether it can be read.
	if !changes("file:e", func() {
		if err := os.Remove(filepath.Join(dir, "e/a")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "e/a"), 0o755); err != nil {
			t.Fatal(err)
		}
	}) || (lockErr != nil && !changes("file:e", chmod("e", 0o311))) {
		t.Error("open of a directory: its entries' kinds, or whether it can be read, do not count")
	}
	chmod("e", 0o755)()
	// Why a path cannot be looked at: missing, or a directory on the way
	// that cannot be searched (os.ReadDir's error is ENOENT, then EACCES).
	if lockErr != nil && (!changes("file:e/none", chmod("e", 0)) || !changes("stat:e/none", chmod("e", 0o755))) {
		t.Error("the kind of a failure does not count")
	}
	write("g.txt", "y")
	if err := os.Symlink("f.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if hash(nil, "stat:link") == hash(nil, "stat:f.txt") || hash(nil, "file:link") != hash(nil, "file:g.txt") {
		t.Error("a link stats as the file it points to, or opens otherwise")
	}
	// Why what a link leads to cannot be looked at (os.Stat's error after
	// Lstat's success): missing, a directory on the way that cannot be
	// searched, a loop of links.
	write(".data/x", "")
	if err := os.Symlink(".data/missing", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	missing := hash(nil, "stat:alias")
	chmod(".data", 0)()
	denied := hash(nil, "stat:alias")
	chmod(".data", 0o755)()
	if err := os.Symlink("../alias", filepath.Join(dir, ".data/missing")); err != nil {
		t.Fatal(err)
	}
	loop := hash(nil, "stat:alias")
	if missing == loop || (lockErr != nil && (missing == denied || denied == loop)) {
		t.Errorf("stat through a link: missing %s, denied %s, loop %s", missing, denied, loop)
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
	base := "/work-test"
	if runtime.GOOS == "windows" {
		base = `Z:\work-test`
	}
	root := filepath.Join(base, "work", "m")
	gotmp := filepath.Join(base, "gotmp")
	goroot := filepath.Join(base, "goroot")
	gomod := filepath.Join(base, "gomod")
	etc := filepath.Join(base, "etc")
	path := filepath.Join(t.TempDir(), "test.log")
	missing := filepath.Join(t.TempDir(), "none")
	t.Setenv("GOTMPDIR", gotmp) // after TempDir, which uses it
	// As on macOS: TMPDIR ends with a separator, and the log names the
	// directory itself without one.
	tmpDir := filepath.Dir(path)
	t.Setenv("TMPDIR", tmpDir+string(filepath.Separator))
	if runtime.GOOS == "windows" {
		t.Setenv("TMP", tmpDir+string(filepath.Separator))
		t.Setenv("TEMP", tmpDir+string(filepath.Separator))
	}
	e := &engine{root: root, cache: filepath.Join(root, ".gomutator") + string(filepath.Separator), goroot: goroot, modCache: gomod, env: os.Environ(),
		cfg: Config{WorkerEnv: []string{"DB=test_{worker}"}}}
	pkgDir := filepath.Join(root, "pkg")
	etcPasswd := etc + string(filepath.Separator) + ".." + string(filepath.Separator) + "etc" + string(filepath.Separator) + "passwd"
	etcHosts := filepath.Join(etc, "hosts")
	unixVirtual := ""
	if runtime.GOOS != "windows" {
		unixVirtual = "open /proc/self/status\nstat /sys/kernel\nopen /dev/null\n"
	}
	log := "# test log\n" +
		"getenv HOME\ngetenv TMPDIR\ngetenv GOTMPDIR\ngetenv TMP\ngetenv TEMP\ngetenv DB\ngetenv GOMUTATOR_MODE\n" +
		"open " + filepath.Join(gotmp, "b001", "x") + "\n" + unixVirtual + "open " + etcPasswd + "\n" +
		"open testdata/a.json\nstat ../migrations/1.sql\n" +
		"chdir " + filepath.Join(pkgDir, "sub") + "\nopen c.txt\nchdir " + root + "\nstat go.mod\n" +
		"open " + filepath.Join(goroot, "src", "fmt", "print.go") + "\nopen " + filepath.Join(gomod, "x@v1", "x.go") + "\nopen " + filepath.Join(root, ".gomutator", "bin", "x") + "\n" +
		"open " + filepath.Join(os.TempDir(), "scratch") + "\nopen " + filepath.Clean(os.TempDir()) + "\nopen " + filepath.Join(root, ".gomutator") + "\n" +
		"open " + etcHosts + "\n"
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	got, _ := e.testLogReads(path, pkgDir, 0)
	// TMP and TEMP are a test's own reads (no os.TempDir reads them, but on
	// Windows, by the system); a chdir counts as a stat of where to; a path
	// with ".." is kept as named.
	want := map[string]bool{"env:HOME": true, "env:TMP": true, "env:TEMP": true, "file:pkg/testdata/a.json": true,
		"stat:pkg/../migrations/1.sql": true, "stat:pkg/sub": true, "file:pkg/sub/c.txt": true, "stat:.": true,
		"stat:go.mod": true, "file:" + etcHosts: true, "file:" + etcPasswd: true}
	if runtime.GOOS == "windows" {
		want["env:TMPDIR"] = true
	}
	if len(got) != len(want) {
		t.Errorf("reads %v, want %v", got, want)
	}
	for k := range want {
		if !got[k] {
			t.Errorf("no %s in %v", k, got)
		}
	}
	if got, ok := e.testLogReads(missing, root, 0); got != nil || ok {
		t.Error("reads from a missing log")
	}
	// A log cut short (empty, without its header, its last line cut) holds
	// what the tests read no more, as go test's own cache reads it; one
	// with nothing read is its header. So does one with a line of no
	// operation and name, or of an operation testing does not write (a
	// TestMain wrote it); an empty line is skipped, as go test does.
	for content, want := range map[string]bool{"": false, "open a\n": false, "# test log\nopen mo": false, "# test log\n": true,
		"# test log\nxpen mode\n": false, "# test log\nopen a\nxyz\n": false, "# test log\ngetenv\n": false,
		"# test log\n\nopen a\n": true, "# test log\ngetenv \n": true} {
		if err := os.WriteFile(missing, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, ok := e.testLogReads(missing, root, 0); ok != want {
			t.Errorf("log %q: whole %v", content, ok)
		}
	}
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	// A module in the temporary directory keeps its files, not its cache.
	tmpRoot := filepath.Join(os.TempDir(), "m")
	e = &engine{root: tmpRoot, cache: filepath.Join(tmpRoot, ".gomutator"), env: os.Environ()}
	if err := os.WriteFile(path, []byte("# test log\nopen "+filepath.Join(tmpRoot, "data.txt")+"\nopen "+filepath.Join(tmpRoot, ".gomutator", "x")+"\nopen "+filepath.Join(os.TempDir(), "other")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.testLogReads(path, tmpRoot, 0); len(got) != 1 || !got["file:data.txt"] {
		t.Errorf("module in the temporary directory: %v", got)
	}
	tmpVar := "TMPDIR"
	if runtime.GOOS == "windows" {
		tmpVar = "TMP"
	}
	// A temporary directory a worker's tests get (--worker-env) is left
	// out, in the module too, from that worker's logs: another worker's is
	// a directory like any.
	e = &engine{root: root, cache: filepath.Join(root, ".gomutator"), cfg: Config{Jobs: 2, WorkerEnv: []string{tmpVar + "=" + filepath.Join(root, ".w{worker}") + string(filepath.Separator)}}}
	if err := os.WriteFile(path, []byte("# test log\nopen "+filepath.Join(root, ".w1")+"\nstat "+filepath.Join(root, ".w0", "TestX", "001")+"\nopen "+filepath.Join(root, "data.txt")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.testLogReads(path, root, 0); len(got) != 2 || !got["file:data.txt"] || !got["file:.w1"] {
		t.Errorf("worker 0's temporary directory: %v", got)
	}
	if got, _ := e.testLogReads(path, root, 1); len(got) != 2 || !got["file:data.txt"] || !got["stat:.w0/TestX/001"] {
		t.Errorf("worker 1's temporary directory: %v", got)
	}
	// A TMPDIR emptied: the tests' is /tmp, not the engine's. TEMP, on
	// Unix, is none.
	if runtime.GOOS != "windows" {
		t.Setenv("TMPDIR", filepath.Join(root, ".data"))
		e = &engine{root: root, cache: filepath.Join(root, ".gomutator"), env: os.Environ(), cfg: Config{Jobs: 1, WorkerEnv: []string{"TMPDIR=", "TEMP=" + filepath.Join(root, ".temp")}}}
		if err := os.WriteFile(path, []byte("# test log\nopen "+filepath.Join(root, ".data", "mode")+"\nopen "+filepath.Join(root, ".temp", "mode")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, _ := e.testLogReads(path, root, 0); len(got) != 2 || !got["file:.data/mode"] || !got["file:.temp/mode"] {
			t.Errorf("TMPDIR emptied, TEMP: %v", got)
		}
	}
	// Only the value a worker's process sees: --worker-env after the
	// environment, the last one given. What the tests read in a directory
	// a variable named before counts.
	t.Setenv("TMP", filepath.Join(root, ".old"))
	t.Setenv("TEMP", filepath.Join(root, ".old"))
	e = &engine{root: root, cache: filepath.Join(root, ".gomutator"), env: os.Environ(),
		cfg: Config{Jobs: 1, WorkerEnv: []string{"TMPDIR=" + filepath.Join(root, ".data"), "TMPDIR=" + filepath.Join(root, ".temp"), "TMP=" + filepath.Join(root, ".temp"), "TEMP=" + filepath.Join(root, ".temp")}}}
	if err := os.WriteFile(path, []byte("# test log\nopen "+filepath.Join(root, ".data", "mode.txt")+"\nopen "+filepath.Join(root, ".old", "mode.txt")+"\nopen "+filepath.Join(root, ".temp", "x")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.testLogReads(path, root, 0); len(got) != 2 || !got["file:.data/mode.txt"] || !got["file:.old/mode.txt"] {
		t.Errorf("temporary directories replaced: %v", got)
	}
	// A temporary directory in the module is left out as the cache is.
	t.Setenv(tmpVar, filepath.Join(root, ".scratch")+string(filepath.Separator))
	if runtime.GOOS == "windows" {
		t.Setenv("TEMP", filepath.Join(root, ".scratch")+string(filepath.Separator))
	}
	e = &engine{root: root, cache: filepath.Join(root, ".gomutator"), env: os.Environ()}
	if err := os.WriteFile(path, []byte("# test log\nopen "+filepath.Join(root, ".scratch")+"\nstat "+filepath.Join(root, ".scratch", "TestX", "001")+"\nopen "+filepath.Join(root, "data.txt")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.testLogReads(path, root, 0); len(got) != 1 || !got["file:data.txt"] {
		t.Errorf("temporary directory in the module: %v", got)
	}
	// A relative one (--worker-env TMPDIR=.scratch) is where the tests
	// have it: under the directory they run in (pkg), not the engine's.
	relEnv := []string{tmpVar + "=.scratch", "GOTMPDIR="}
	if runtime.GOOS == "windows" {
		relEnv = append(relEnv, "TEMP=.scratch")
	}
	e = &engine{root: root, cache: filepath.Join(root, ".gomutator"), env: os.Environ(), cfg: Config{Jobs: 1, WorkerEnv: relEnv}}
	if err := os.WriteFile(path, []byte("# test log\nopen "+filepath.Join(pkgDir, ".scratch", "TestX", "001", "data")+"\nopen "+filepath.Join(root, ".scratch", "data")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.testLogReads(path, pkgDir, 0); len(got) != 1 || !got["file:.scratch/data"] {
		t.Errorf("a relative temporary directory: %v", got)
	}
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	// Directories not known (empty) skip nothing.
	t.Setenv("GOTMPDIR", "")
	e = &engine{root: root}
	if got, _ := e.testLogReads(path, pkgDir, 0); !got["file:"+filepath.Join(goroot, "src", "fmt", "print.go")] || !got["file:pkg/testdata/a.json"] {
		t.Errorf("with no directories to skip: %v", got)
	}
}

// TestTestLogReadsThroughLinks: the module and the temporary directory
// named by what a link points to (filepath.EvalSymlinks: /private/var on
// macOS), as a test that resolves links names them.
func TestTestLogReadsThroughLinks(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := func(name string) (real, linked string) {
		real, linked = filepath.Join(base, name), filepath.Join(base, name+".link")
		if err := os.Mkdir(real, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, linked); err != nil {
			t.Fatal(err)
		}
		return real, linked
	}
	realRoot, root := link("m")
	realTmp, tmp := link("tmp")
	t.Setenv("TMPDIR", tmp)
	if runtime.GOOS == "windows" {
		t.Setenv("TMP", tmp)
		t.Setenv("TEMP", tmp)
	}
	t.Setenv("GOTMPDIR", "")
	path := filepath.Join(base, "test.log")
	other := filepath.Join(base, "other")
	log := "# test log\nopen " + filepath.Join(realRoot, "testdata", "a.json") + "\nstat " + filepath.Join(realRoot, ".gomutator", "x") + "\nstat " + filepath.Join(realTmp, "TestX", "001") + "\nopen " + other + "\n"
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &engine{root: root, cache: filepath.Join(root, ".gomutator"), env: os.Environ()}
	if got, _ := e.testLogReads(path, root, 0); fmt.Sprint(got) != "map[file:"+other+":true file:testdata/a.json:true]" {
		t.Errorf("reads %v", got)
	}
	// The cache a link in the module, to a directory in it: left out as it
	// resolves, too.
	if err := os.Mkdir(filepath.Join(realRoot, ".store"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".store", filepath.Join(realRoot, ".alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# test log\nopen "+realRoot+"/.store\nopen "+realRoot+"/.store/x\nopen "+realRoot+"/data\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e = &engine{root: root, cache: filepath.Join(root, ".alias")}
	if got, _ := e.testLogReads(path, root, 0); fmt.Sprint(got) != "map[file:data:true]" {
		t.Errorf("reads with the cache through a link %v", got)
	}
}

// TestTestLogReadsLines: a line of any length, and names that only start
// with two dots.
func TestTestLogReadsLines(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "test.log")
	t.Setenv("TMPDIR", filepath.Dir(path)) // a sibling: the root's parent is no temporary directory
	log := "# test log\nstat " + strings.Repeat("x", 70_000) + "\nopen mode.txt\nopen ..flag\nopen ../up\n"
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &engine{root: root, cache: filepath.Join(root, ".gomutator"), env: os.Environ()}
	got, _ := e.testLogReads(path, root, 0)
	if up := "file:../up"; !got["file:mode.txt"] || !got["file:..flag"] || !got[up] || len(got) != 4 {
		t.Errorf("%d reads: mode.txt %v, ..flag %v, %s %v (%v)", len(got), got["file:mode.txt"], got["file:..flag"], up, got[up], got)
	}
}

// TestTestLogReadsDotDotThroughLink: redir/../mode.txt, with redir a link
// to dir/inner, is dir/mode.txt (the OS takes ".." after the link), not
// mode.txt: the read is kept as named, and hashed as the OS opens it.
func TestTestLogReadsDotDotThroughLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves .. lexically before symlinks")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "dir", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("dir", "inner"), filepath.Join(root, "redir")); err != nil {
		t.Fatal(err)
	}
	write("mode.txt", "a")
	write("dir/mode.txt", "a")
	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.WriteFile(path, []byte("# test log\nopen redir/../mode.txt\nopen dir/inner/../mode.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &engine{root: root, cache: filepath.Join(root, ".gomutator"), env: os.Environ(), snap: newSnapshot(), next: newSnapshot()}
	got, _ := e.testLogReads(path, root, 0)
	named := "file:redir/../mode.txt"
	if !got[named] || !got["file:dir/inner/../mode.txt"] || len(got) != 2 {
		t.Fatalf("reads %v, want %s and file:dir/inner/../mode.txt", got, named)
	}
	before := e.readHash(named)
	write("mode.txt", "b")
	e.snap, e.next = newSnapshot(), newSnapshot()
	if e.readHash(named) != before {
		t.Error("mode.txt, which the test did not read, changed the hash")
	}
	write("dir/mode.txt", "b")
	e.snap, e.next = newSnapshot(), newSnapshot()
	if e.readHash(named) == before {
		t.Error("dir/mode.txt, which the test read, did not change the hash")
	}
}

// TestTestLogReadsDotDotAsNamed: a path with ".." is kept as named even
// where, as the log is read, it leads to the file Clean names (redir a link
// to a directory beside mode.txt), or to nothing (the file is not there
// yet): the link pointed elsewhere, or the file made, the test reads
// another.
func TestTestLogReadsDotDotAsNamed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves .. lexically before symlinks")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target string) {
		t.Helper()
		_ = os.Remove(filepath.Join(root, "redir"))
		if err := os.Symlink(target, filepath.Join(root, "redir")); err != nil {
			t.Fatal(err)
		}
	}
	write("mode", "a")
	write("local/x", "")
	write("d/inner/x", "")
	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.WriteFile(path, []byte("# test log\nopen redir/../mode\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &engine{root: root, cache: filepath.Join(root, ".gomutator"), env: os.Environ(), snap: newSnapshot(), next: newSnapshot()}
	for _, c := range []struct {
		name    string
		target  string // of redir, as the log is read
		dMode   bool   // d/mode is there then
		then    func() // the change the test sees
		changed bool
	}{
		{"leads to mode, then elsewhere", "local", false, func() { link(filepath.Join("d", "inner")) }, true},
		{"leads nowhere, then the file is made", filepath.Join("d", "inner"), false, func() { write("d/mode", "b") }, true},
		{"leads to d/mode, mode beside changed", filepath.Join("d", "inner"), true, func() { write("mode", "c") }, false},
		{"leads to d/mode, which changed", filepath.Join("d", "inner"), true, func() { write("d/mode", "bb") }, true},
	} {
		_ = os.Remove(filepath.Join(root, "d", "mode"))
		if c.dMode {
			write("d/mode", "b")
		}
		link(c.target)
		got, ok := e.testLogReads(path, root, 0)
		if !ok || len(got) != 1 || !got["file:redir/../mode"] {
			t.Errorf("%s: reads %v", c.name, got)
			continue
		}
		before := e.readHash("file:redir/../mode")
		c.then()
		if changed := e.readHash("file:redir/../mode") != before; changed != c.changed {
			t.Errorf("%s: hash changed %v, want %v", c.name, changed, c.changed)
		}
	}
}

// TestTestLogReadsChdir: a directory a test changed to counts as a stat
// of it (go test's cache hashes it so): there or not, a directory or not,
// its permissions; not what it holds.
// TestStartedProcess: os.StartProcess logs the open of the program
// (testlog.Open in os/exec.go), so tests that started a process leave a log
// naming a file that can be executed, or one that is gone. One gone from the
// worker's temporary directory is the tests' own; a log that cannot be read
// may name any. A program's name is relative to the directory its process
// starts in, which os looks at next (the stat of ProcAttr.Dir): a file of
// that name in the tests' directory that cannot be executed said that no
// process started.
func TestStartedProcess(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	for name, mode := range map[string]os.FileMode{"data.txt": 0o644, "tool": 0o755, "sub/tool": 0o700, "sub/data.txt": 0o755, "sub/note.txt": 0o644, "sub/in/note.txt": 0o755} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), nil, mode); err != nil {
			t.Fatal(err)
		}
	}
	e := &engine{root: root, cache: filepath.Join(root, ".gomutator"), env: append(os.Environ(), "TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp), snap: newSnapshot(), next: newSnapshot()}
	path := filepath.Join(t.TempDir(), "test.log")
	for _, c := range []struct {
		name, log string
		want      bool
	}{
		{"nothing", "", false},
		{"a file that cannot be executed", "open " + filepath.Join(root, "data.txt") + "\nstat " + filepath.Join(root, "tool") + "\ngetenv HOME\n", runtime.GOOS == "windows"},
		{"a directory", "open " + root + "\nopen sub\n", false},
		{"a program", "open " + filepath.Join(root, "tool") + "\n", true},
		{"a program by a relative name", "open data.txt\nopen tool\n", true},
		{"a program after a chdir", "chdir sub\nopen tool\n", true},
		{"no program after a chdir", "chdir sub\nopen ../data.txt\n", runtime.GOOS == "windows"},
		{"a program of the directory its process starts in", "open data.txt\nstat sub\n", true},
		{"a program of that directory, after a chdir", "chdir sub\nopen ./note.txt\nstat in\n", true},
		{"no program there after a chdir", "chdir sub\nopen ./note.txt\nstat ..\n", runtime.GOOS == "windows"},
		{"no program in the directory looked at next", "open data.txt\nstat " + filepath.Join(root, "tool") + "\nstat sub\n", runtime.GOOS == "windows"},
		{"a directory looked at later", "open data.txt\ngetenv HOME\nstat sub\n", runtime.GOOS == "windows"},
		{"a file gone", "open " + filepath.Join(root, "gone") + "\n", true},
		{"a file gone from the temporary directory", "open " + filepath.Join(tmp, "built", "prog") + "\n", false},
	} {
		if err := os.WriteFile(path, []byte("# test log\n"+c.log), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := e.startedProcess(path, root, 0); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if !e.startedProcess(filepath.Join(root, "no.log"), root, 0) {
		t.Error("no log: no process")
	}
}

func TestTestLogReadsChdir(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(root, "gate")
	if err := os.Mkdir(gate, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "test.log")
	if err := os.WriteFile(path, []byte("# test log\nchdir "+gate+"\nopen x\nchdir "+root+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &engine{root: root, cache: filepath.Join(root, ".gomutator"), env: os.Environ(), snap: newSnapshot(), next: newSnapshot()}
	got, _ := e.testLogReads(path, root, 0)
	if len(got) != 3 || !got["stat:gate"] || !got["file:gate/x"] || !got["stat:."] {
		t.Fatalf("reads %v", got)
	}
	before := e.readHash("stat:gate")
	if err := os.WriteFile(filepath.Join(gate, "new"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if e.readHash("stat:gate") != before {
		t.Error("a file made in the directory changed its hash")
	}
	if err := os.RemoveAll(gate); err != nil {
		t.Fatal(err)
	}
	if e.readHash("stat:gate") == before {
		t.Error("the directory removed: same hash")
	}
}

// TestHashInputs: the hash of a run's inputs changes with every file and
// setting a run depends on, and not with the others.
func TestHashInputs(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"p/a.go", "p/c.go", "p/a_test.go", "p/x_test.go", "p/e.txt", "p/te.txt", "p/xe.txt", "p/a.s", "p/x.h", "p/other.txt",
		"p/testdata/in.txt", "p/testdata/sub/in.txt", "q/q.go", "q/testdata/in.txt", "read.txt"} {
		write(f, f)
	}
	// Links in testdata, before in.txt in the walk: to a directory, and to
	// nothing. The walk goes past them.
	for name, to := range map[string]string{"a_link": "sub", "b_broken": "none"} {
		if err := os.Symlink(to, filepath.Join(root, "p/testdata", name)); err != nil {
			t.Fatal(err)
		}
	}
	list := func(dir string) *listPkg { return &listPkg{Dir: filepath.Join(root, dir)} }
	p := list("p")
	p.GoFiles, p.CgoFiles, p.TestGoFiles, p.XTestGoFiles = []string{"a.go"}, []string{"c.go"}, []string{"a_test.go"}, []string{"x_test.go"}
	p.EmbedFiles, p.TestEmbedFiles, p.XTestEmbedFiles = []string{"e.txt"}, []string{"te.txt"}, []string{"xe.txt"}
	p.SFiles, p.HFiles = []string{"a.s"}, []string{"x.h"}
	p.Deps = []string{"x.org/y"}
	q := list("q")
	q.GoFiles = []string{"q.go"} // not tested: its testdata does not count
	e := &engine{root: root, envHash: "env", order: []string{"m/p", "m/q"},
		pkgs:     map[string]*pkgData{"m/p": {list: p}, "m/q": {list: q}},
		modOf:    map[string]string{"x.org/y": "x.org/y@v1", "x.org/z": "x.org/z@v1"},
		testDeps: map[string][]string{"m/p": {"m/p", "x.org/z"}},
		env:      []string{"A=1", "B=1", "C=1", "D=1"},
		snap:     newSnapshot()}
	reads := map[string]string{"env:A": "", "env:B": "", "env:C": "", "env:D": "", "file:read.txt": ""}
	e.snap.Binaries["m/p"] = &BinaryState{Reads: reads}
	hash := func() string {
		t.Helper()
		e.next = newSnapshot()
		h, err := e.hashInputs()
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	base := hash()
	for range 5 {
		if h := hash(); h != base {
			t.Fatalf("the same inputs: %s, then %s", base, h)
		}
	}
	if len(base) != 16 {
		t.Errorf("hash %q", base)
	}
	// Each change is undone after the check.
	for _, c := range []struct {
		name   string
		change func() func()
		same   bool
	}{
		{"envHash", func() func() { e.envHash = "env2"; return func() { e.envHash = "env" } }, false},
		{"module of a dependency", func() func() {
			e.modOf["x.org/y"] = "x.org/y@v2"
			return func() { e.modOf["x.org/y"] = "x.org/y@v1" }
		}, false},
		{"module linked into the test binary", func() func() {
			e.modOf["x.org/z"] = "x.org/z@v2"
			return func() { e.modOf["x.org/z"] = "x.org/z@v1" }
		}, false},
		{"environment variable read", func() func() { e.env[2] = "C=2"; return func() { e.env[2] = "C=1" } }, false},
		{"file read", func() func() { write("read.txt", "2"); return func() { write("read.txt", "read.txt") } }, false},
		{"testdata, added", func() func() {
			write("p/testdata/sub/new.txt", "")
			return func() { _ = os.Remove(filepath.Join(root, "p/testdata/sub/new.txt")) }
		}, false},
		{"testdata, a directory added", func() func() {
			_ = os.Mkdir(filepath.Join(root, "p/testdata/dir"), 0o755)
			return func() { _ = os.Remove(filepath.Join(root, "p/testdata/dir")) }
		}, true},
		{"a file not in the package", func() func() { write("p/other.txt", "2"); return func() {} }, true},
		{"testdata of a package not tested", func() func() { write("q/testdata/in.txt", "2"); return func() {} }, true},
	} {
		undo := c.change()
		if h := hash(); (h == base) != c.same {
			t.Errorf("%s: hash %s, before %s", c.name, h, base)
		}
		undo()
	}
	for _, f := range []string{"p/a.go", "p/c.go", "p/a_test.go", "p/x_test.go", "p/e.txt", "p/te.txt", "p/xe.txt", "p/a.s", "p/x.h", "p/testdata/in.txt", "p/testdata/sub/in.txt", "q/q.go"} {
		write(f, "changed "+f)
		if h := hash(); h == base {
			t.Errorf("%s changed: same hash", f)
		}
		write(f, f)
	}
	if err := os.Remove(filepath.Join(root, "p/a.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.hashInputs(); err == nil {
		t.Error("a file of the package missing: no error")
	}
}

// TestLocalDeps: a package of a module replaced by a directory counts by its
// files; one of a module with a version by the version.
func TestLocalDeps(t *testing.T) {
	dir := t.TempDir()
	write := func(src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "lib.go"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	local := &listPkg{ImportPath: "dep.example/lib", Dir: dir, GoFiles: []string{"lib.go"},
		Module: &listModule{Path: "dep.example/lib", Version: "v1.0.0", Replace: &listModule{Path: "../lib"}}}
	pinned := &listPkg{ImportPath: "x.org/y", Module: &listModule{Path: "x.org/y", Version: "v1.0.0", Replace: &listModule{Path: "x.org/z", Version: "v1.1.0"}}}
	modOf := func() map[string]string {
		t.Helper()
		e := &engine{root: dir, snap: newSnapshot(), next: newSnapshot()}
		if err := e.readPackages([]*listPkg{local, pinned}); err != nil {
			t.Fatal(err)
		}
		if err := e.hashLocalDeps(); err != nil {
			t.Fatal(err)
		}
		return e.modOf
	}
	write("package lib\n")
	before := modOf()
	write("package lib\n\nconst X = 1\n")
	after := modOf()
	if before[local.ImportPath] == after[local.ImportPath] || !strings.HasPrefix(after[local.ImportPath], "dep.example/lib@v1.0.0=>../lib@ ") {
		t.Errorf("the local module before and after an edit: %q, %q", before[local.ImportPath], after[local.ImportPath])
	}
	if before[pinned.ImportPath] != "x.org/y@v1.0.0=>x.org/z@v1.1.0" || after[pinned.ImportPath] != before[pinned.ImportPath] {
		t.Errorf("a module with a version: %q, %q", before[pinned.ImportPath], after[pinned.ImportPath])
	}
	write("package lib\n\nfunc F() int\n")
	if err := os.WriteFile(filepath.Join(dir, "f_arm64.s"), []byte("TEXT ·F(SB), 0, $0-8\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	withAsm := modOf()
	if err := os.WriteFile(filepath.Join(dir, "f_arm64.s"), []byte("TEXT ·F(SB), 0, $0-8\n\tRET\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if modOf()[local.ImportPath] == withAsm[local.ImportPath] {
		t.Error("an edit to the assembly: the same hash")
	}
	// A file that is a symbolic link counts by what it links to.
	target := filepath.Join(t.TempDir(), "impl.go")
	if err := os.WriteFile(target, []byte("package lib\n\nfunc V() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "impl.go")); err != nil {
		t.Skip("no symbolic links:", err)
	}
	linked := modOf()
	if err := os.WriteFile(target, []byte("package lib\n\nfunc V() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if modOf()[local.ImportPath] == linked[local.ImportPath] {
		t.Error("an edit to a linked file: the same hash")
	}
	local.Dir = filepath.Join(dir, "missing")
	if err := (&engine{root: dir, snap: newSnapshot(), next: newSnapshot(), modOf: map[string]string{}, localDeps: []*listPkg{local}}).hashLocalDeps(); err == nil {
		t.Error("a directory that is gone: no error")
	}
}
