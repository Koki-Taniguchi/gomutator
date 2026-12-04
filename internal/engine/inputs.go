package engine

import (
	"bytes"
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// What a test binary depends on besides the module's own files: the modules
// it links (go.sum, by binary rather than for the whole module) and what its
// tests read while they run (-test.testlogfile, as go test's own cache
// does): files outside testdata, such as ../migrations/*.sql, and
// environment variables. Both are part of the binary's fingerprint, and a
// change collects its tests' coverage again.

// moduleOf returns the module of a non-main package as path@version, with
// its replacement.
func moduleOf(p *listPkg) string {
	m := p.Module
	if m == nil || m.Main {
		return ""
	}
	s := m.Path + "@" + m.Version
	if r := m.Replace; r != nil {
		s += "=>" + r.Path + "@" + r.Version
	}
	return s
}

// modulesHash hashes the modules (with their package/build-variant identifiers)
// of the packages deps, including test-only variants like `bridge [p.test]`.
func (e *engine) modulesHash(deps []string) string {
	seen := map[string]bool{}
	var mods []string
	for _, d := range deps {
		if m := e.modOf[d]; m != "" {
			entry := d + " " + m
			if !seen[entry] {
				seen[entry] = true
				mods = append(mods, entry)
			}
		}
	}
	sort.Strings(mods)
	return hashStrings(mods...)
}

// binModules hashes the modules linked into the test binary of package ip.
func (e *engine) binModules(ip string) string {
	return e.modulesHash(e.testDeps[ip])
}

// goModHeader keeps of go.mod what applies to every package (module, go,
// toolchain, godebug); requirements and replacements count by binary.
func goModHeader(b []byte) string {
	var keep []string
	block := ""
	for line := range strings.SplitSeq(string(b), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case block != "":
			if f[0] == ")" {
				block = ""
			} else if block == "godebug" {
				keep = append(keep, "godebug "+strings.Join(f, " "))
			}
		case len(f) == 2 && f[1] == "(":
			block = f[0]
		case f[0] == "module" || f[0] == "go" || f[0] == "toolchain" || f[0] == "godebug":
			keep = append(keep, strings.Join(f, " "))
		}
	}
	return strings.Join(keep, "\n")
}

// testLogReads parses a test log written in dir by a process of worker: the
// files the tests opened (file:) or stat'ed (stat:), the directories they
// changed to (stat:, as go test's cache takes them: what they are, not what
// they hold) and the environment variables they read (env:), as keys for
// readHash. Temporary directories, the cache, GOROOT, the module cache (its
// files change with the module versions) are left out, and so are the
// variables that pick the temporary directory and the worker's own
// (--worker-env). A path can be named through a symbolic link or after it
// (filepath.EvalSymlinks: /var and /private/var on macOS): both count. ok
// is false for a log that is not whole as go test's cache takes it: its
// header, then lines of an operation it knows and a name, the last with its
// line break.
func (e *engine) testLogReads(path, dir string, worker int) (reads map[string]bool, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false // removed, or never written: what the tests read is not known
	}
	// The header testing writes first, and a line break last (testlogMagic
	// and computeTestInputsID in cmd/go/internal/test).
	b, ok = bytes.CutPrefix(b, []byte("# test log\n"))
	if !ok || len(b) > 0 && b[len(b)-1] != '\n' {
		return nil, false
	}
	e.readDirsOnce.Do(e.setReadDirs)
	roots := e.readRoots
	// The worker's temporary directories, a relative one as its tests have
	// it: under the directory they run in.
	var temp []string
	for _, d := range e.readTemp[worker%len(e.readTemp)] {
		if !filepath.IsAbs(d) {
			d = filepath.Join(dir, d)
		}
		temp = append(temp, d)
	}
	tempAll, tempInner := e.resolvedDirs(temp)
	skipDirs := slices.Concat(e.readSkip, tempAll)
	inner := slices.Concat(e.readInner, tempInner)
	// os.TempDir reads TMPDIR on Unix (Windows asks the system: TMP and
	// TEMP are read by no one but a test), and t.TempDir GOTMPDIR, for a
	// test that only makes a temporary file; the worker's own variables
	// have values readHash cannot see — except GOFLAGS, which the engine
	// always rewrites with -overlay=<path> and hashes via effectiveGoFlags.
	ci := runtime.GOOS == "windows"
	skipEnv := map[string]bool{"GOTMPDIR": true, "TMPDIR": !ci}
	for _, kv := range e.cfg.WorkerEnv {
		name, _, _ := strings.Cut(kv, "=")
		if envNameEqual(name, "GOFLAGS", ci) {
			continue
		}
		if ci {
			name = strings.ToUpper(name)
		}
		skipEnv[name] = true
	}
	reads = map[string]bool{}
	cwd := dir
	workerDepGoFlags := e.goFlagsDependsOnWorker()
	for l := range bytes.Lines(b) { // a line of any length
		line := strings.TrimSuffix(string(l), "\n")
		if line == "" {
			continue // as go test's cache does: testing writes none
		}
		op, arg, ok := strings.Cut(line, " ")
		if !ok {
			return nil, false
		}
		switch op {
		default:
			return nil, false
		case "getenv":
			key := arg
			if ci {
				key = strings.ToUpper(arg)
			}
			if !skipEnv[key] && !isReservedWorkerEnv(arg, ci) {
				if workerDepGoFlags && envNameEqual(arg, "GOFLAGS", ci) {
					// Different workers observe different GOFLAGS ({worker}
					// placeholder with Jobs > 1): treat as unlogged (Blind)
					// rather than comparing against a single worker's value.
					return nil, false
				}
				reads["env:"+arg] = true
			}
		case "open", "stat", "chdir":
			raw := arg
			if !filepath.IsAbs(raw) {
				raw = cwd + string(filepath.Separator) + raw
			}
			if op == "chdir" { // os.Getwd's name, as the next relative ones are under
				cwd = raw
			}
			key, at, known := e.readKey(raw, arg, roots)
			switch {
			case !known: // where a ".." leads is not known: kept
			case at != "":
				if under(at, inner) {
					continue
				}
			case under(outside(raw, arg), skipDirs):
				continue
			}
			// A stat sees that a directory is one, not what it holds; so
			// does a chdir.
			reads[map[string]string{"open": "file:", "stat": "stat:", "chdir": "stat:"}[op]+key] = true
		}
	}
	return reads, true
}

// startedProcess reports whether the tests whose log is at path, written in
// dir by a process of worker, may have started a process: os.StartProcess
// logs the open of the program, so a log that names no file that can be
// executed has none. The program's name is relative to the directory the
// process is started in, which the log has in the line that follows (the
// stat of ProcAttr.Dir), where os looks at it. A file that is gone counts,
// but in the worker's temporary directories: a program built there was
// built by a go command the tests started, itself opened. Without a mode
// to tell (Windows), every file counts.
//
// What it cannot see: a program whose mode changed since, or one started
// in another directory that os did not look at (a ProcAttr with Sys). The
// host's records have those processes where the system tells of them, the
// ones waited for and the others (rt/host, startedKids: Linux, Darwin);
// this is for the other systems.
func (e *engine) startedProcess(path, dir string, worker int) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	e.readDirsOnce.Do(e.setReadDirs)
	var temp []string
	for _, d := range e.readTemp[worker%len(e.readTemp)] {
		if !filepath.IsAbs(d) {
			d = filepath.Join(dir, d)
		}
		temp = append(temp, d)
	}
	temp, _ = e.resolvedDirs(temp)
	program := func(fi os.FileInfo) bool {
		return fi.Mode().IsRegular() && (fi.Mode()&0o111 != 0 || runtime.GOOS == "windows")
	}
	cwd := dir
	lines := strings.Split(string(b), "\n")
	for i, l := range lines {
		op, arg, _ := strings.Cut(l, " ")
		if op != "open" && op != "chdir" {
			continue
		}
		name := arg
		if !filepath.IsAbs(arg) {
			name = filepath.Join(cwd, arg)
		}
		if op == "chdir" {
			cwd = name
			continue
		}
		switch fi, err := os.Stat(name); {
		case err != nil:
			if !under(filepath.Clean(name), temp) {
				return true
			}
		case program(fi):
			return true
		}
		if next, in, _ := strings.Cut(lines[min(i+1, len(lines)-1)], " "); next == "stat" && !filepath.IsAbs(arg) {
			if !filepath.IsAbs(in) {
				in = filepath.Join(cwd, in)
			}
			if fi, err := os.Stat(filepath.Join(in, arg)); err == nil && program(fi) {
				return true
			}
		}
	}
	return false
}

// dotDot reports whether name has a ".." element.
func dotDot(name string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(name), "/"), "..")
}

// readKey returns the key of path raw (absolute, as the OS opens it), which
// the test named arg: relative to the module's root where it is there.
// at is, for a module's file, where it is in the module (the root joined to
// it), for the directories inside it left out; "" for one outside.
//
// A path with a ".." element is kept as the test named it (only the root
// left out), whether where it leads is there yet or not, or is the file
// Clean names now: after a link, the OS takes ".." from where the link
// leads, so for readHash to open what the test did, as the links are then,
// the name must stay. Where it leads now decides whether it is left out:
// known is false where it leads nowhere (it is kept).
func (e *engine) readKey(raw, arg string, roots []string) (key, at string, known bool) {
	if !dotDot(arg) {
		p := filepath.Clean(raw)
		// The module's files count even where the module is under a
		// directory skipped (a module in the temporary directory).
		if r, ok := relTo(roots, p); ok {
			return filepath.ToSlash(r), filepath.Join(e.root, r), true
		}
		return p, "", true
	}
	key = raw
	for _, root := range roots {
		if prefix := strings.TrimSuffix(root, string(filepath.Separator)) + string(filepath.Separator); root != "" && strings.HasPrefix(raw, prefix) {
			key = filepath.ToSlash(strings.TrimPrefix(raw, prefix))
			break
		}
	}
	real, err := filepath.EvalSymlinks(raw)
	if err != nil {
		return key, "", false
	}
	if r, ok := relTo(roots, real); ok {
		return key, filepath.Join(e.root, r), true
	}
	return key, "", true
}

// outside returns where path raw, which the test named arg, is outside the
// module, for the directories left out: where it leads for a ".." path
// (readKey found it leads somewhere), else its clean name.
func outside(raw, arg string) string {
	if dotDot(arg) {
		if real, err := filepath.EvalSymlinks(raw); err == nil {
			return real
		}
	}
	return filepath.Clean(raw)
}

// setReadDirs sets, once a run, the directories testLogReads takes the
// reads against: the module's root, the directories left out, and those of
// them inside the module (the cache, a TMPDIR there); for each worker, its
// temporary directories (workerTemp), which only its tests' logs leave out,
// as the tests have them (testLogReads resolves them: a relative one is
// under the directory the tests run in).
func (e *engine) setReadDirs() {
	real, _ := filepath.EvalSymlinks(e.root)
	e.readRoots = []string{e.root, real}
	e.readSkip, e.readInner = e.resolvedDirs([]string{e.cache, e.goroot, e.modCache, "/dev", "/proc", "/sys"})
	n := max(e.cfg.Jobs, 1)
	e.readTemp = make([][]string, n)
	for w := range n {
		e.readTemp[w] = workerTemp(e.workerEnv(w))
	}
}

// resolvedDirs returns dirs, each also as its links resolve ("" where it
// does not: under and relTo skip it), and those of them inside the module.
func (e *engine) resolvedDirs(dirs []string) (all, inner []string) {
	for _, d := range dirs {
		real, _ := filepath.EvalSymlinks(d)
		all = append(all, d, real)
	}
	for _, d := range all {
		if r, ok := relTo(e.readRoots, d); ok && r != "." {
			inner = append(inner, filepath.Join(e.root, r))
		}
	}
	return all, inner
}

// workerTemp returns the temporary directories of a process with
// environment env: the one os.TempDir gives it (on Unix TMPDIR, or /tmp
// where it is empty; on Windows TMP, TEMP, or USERPROFILE), and GOTMPDIR,
// where the go commands it runs make theirs. Of each variable the last
// value counts (--worker-env after the engine's): one it replaced is no
// temporary directory, and what the tests read there counts.
func workerTemp(env []string) []string {
	return workerTempFor(env, runtime.GOOS == "windows")
}

func workerTempFor(env []string, windows bool) []string {
	last := map[string]string{}
	for _, kv := range env {
		name, v, _ := strings.Cut(kv, "=")
		if windows {
			name = strings.ToUpper(name)
		}
		last[name] = v
	}
	var temp string
	if windows {
		temp = cmp.Or(last["TMP"], last["TEMP"], last["USERPROFILE"], os.TempDir())
	} else {
		temp = cmp.Or(last["TMPDIR"], "/tmp")
	}
	dirs := []string{temp}
	if last["GOTMPDIR"] != "" {
		dirs = append(dirs, last["GOTMPDIR"])
	}
	return dirs
}

// relTo returns p relative to the first of roots (absolute, or "") it is in.
func relTo(roots []string, p string) (string, bool) {
	for _, root := range roots {
		// Rel("", p) fails; "..x" is a name in root, ".." and "../x" are not.
		if r, err := filepath.Rel(root, p); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return r, true
		}
	}
	return "", false
}

func under(p string, dirs []string) bool {
	for _, d := range dirs {
		// Clean: TMPDIR ends with a separator on macOS, and p is clean.
		if d = filepath.Clean(d); d != "." && (p == d || strings.HasPrefix(p, strings.TrimSuffix(d, string(filepath.Separator))+string(filepath.Separator))) {
			return true
		}
	}
	return false
}

// readHash hashes what a test read now: a variable's value, a file's
// content, a directory's names and their kinds, and whether it could be
// read; of what it stat'ed, the kind and the
// permissions (of a link, and of what it points to: the log does not tell
// Stat from Lstat), and a regular file's content too. A directory a test
// stat'ed counts by its kind and permissions only: its times change with
// every file made in it (an editor saving through a rename), and the
// directories above the module, which resolving a link stats, with every
// temporary file. A special file (a FIFO, a device) is never opened:
// reading it can block.
func readHashEnv(env []string, name string, caseInsensitive bool) string {
	for _, kv := range slices.Backward(env) {
		if k, v, ok := strings.Cut(kv, "="); ok && envNameEqual(k, name, caseInsensitive) {
			return hashStrings(v)
		}
	}
	return "unset"
}

func (e *engine) readHash(key string) string {
	kind, name, _ := strings.Cut(key, ":")
	if kind == "env" {
		ci := runtime.GOOS == "windows"
		if e.cache != "" && envNameEqual(name, "GOFLAGS", ci) {
			if e.goFlagsDependsOnWorker() {
				// Current configuration exposes distinct GOFLAGS per worker:
				// never match a hash recorded under -j 1.
				return "worker-dependent"
			}
			return hashStrings(effectiveGoFlags(e.goFlags, e.cfg.WorkerEnv, e.overlayForGoFlags(), 0, ci))
		}
		return readHashEnv(e.env, name, ci)
	}
	p := filepath.FromSlash(name)
	if !filepath.IsAbs(p) {
		// Not Join, which would Clean a ".." away (readKey).
		p = strings.TrimSuffix(e.root, string(filepath.Separator)) + string(filepath.Separator) + p
	}
	if kind == "stat" {
		lst, err := os.Lstat(p)
		if err != nil {
			return errHash(err)
		}
		parts := []string{lst.Mode().String()}
		// A link to nothing, through a directory that cannot be searched,
		// or into a loop: why, as for the path itself.
		if st, err := os.Stat(p); err != nil {
			parts = append(parts, errHash(err))
		} else {
			parts = append(parts, st.Mode().String())
			if st.Mode().IsRegular() {
				h, err := e.fileHash(p)
				if err != nil {
					h = "unreadable " + errHash(err)
				}
				parts = append(parts, h)
			}
		}
		return hashStrings(parts...)
	}
	st, err := os.Stat(p)
	switch {
	case err != nil:
		return errHash(err)
	case !st.IsDir() && !st.Mode().IsRegular():
		return hashStrings("special", st.Mode().String())
	case st.IsDir():
		// What os.ReadDir gives: the names, their kinds, and whether it
		// failed (a directory that cannot be read).
		ents, err := os.ReadDir(p)
		names := []string{"dir", errHash(err)}
		for _, de := range ents {
			names = append(names, de.Name(), de.Type().String())
		}
		return hashStrings(names...)
	}
	h, err := e.fileHash(p)
	if err != nil {
		return "unreadable " + errHash(err)
	}
	return h
}

// errHash names what a test can tell of a failure to read or look at a
// path: that it does not exist ("missing"), or the errno (permission denied,
// not a directory, ...); "" for none.
func errHash(err error) string {
	var errno syscall.Errno
	switch {
	case err == nil:
		return ""
	case errors.Is(err, fs.ErrNotExist):
		return "missing"
	case errors.As(err, &errno):
		return "errno " + strconv.Itoa(int(errno))
	}
	return "error"
}

// readsChanged reports whether something a binary's tests read changed.
func (e *engine) readsChanged(reads map[string]string) bool {
	for k, h := range reads {
		if e.readHash(k) != h {
			return true
		}
	}
	return false
}

// readsHash hashes recorded reads for a fingerprint.
func readsHash(reads map[string]string) string {
	var parts []string
	for k, h := range reads {
		parts = append(parts, k+"="+h)
	}
	sort.Strings(parts)
	return hashStrings(parts...)
}
