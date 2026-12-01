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

// modulesHash hashes the modules of the packages deps.
func (e *engine) modulesHash(deps []string) string {
	seen := map[string]bool{}
	var mods []string
	for _, d := range deps {
		if m := e.modOf[d]; m != "" && !seen[m] {
			seen[m] = true
			mods = append(mods, m)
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

// testLogReads parses a test log written in dir by a process of worker: the files the tests opened
// (file:) or stat'ed (stat:) and the environment variables they read (env:),
// as keys for readHash. Temporary directories, the cache, GOROOT, the module
// cache (its files change with the module versions) and the runtime's own
// variables are left out. A path can be named through a symbolic link or
// after it (filepath.EvalSymlinks: /var and /private/var on macOS): both
// count.
func (e *engine) testLogReads(path, dir string, worker int) (reads map[string]bool, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false // removed, or never written: what the tests read is not known
	}
	// Whole as go test's cache takes it: the header testing writes first,
	// and a line break last (testlogMagic in cmd/go/internal/test).
	if !bytes.HasPrefix(b, []byte("# test log\n")) || b[len(b)-1] != '\n' {
		return nil, false
	}
	e.readDirsOnce.Do(e.setReadDirs)
	roots := e.readRoots
	skipDirs := slices.Concat(e.readSkip, e.readTemp[worker%len(e.readTemp)])
	inner := slices.Concat(e.readInner, e.readTempInner[worker%len(e.readTempInner)])
	skipEnv := map[string]bool{"TMPDIR": true, "GOTMPDIR": true, "TMP": true, "TEMP": true}
	for _, kv := range e.cfg.WorkerEnv {
		name, _, _ := strings.Cut(kv, "=")
		skipEnv[name] = true
	}
	reads = map[string]bool{}
	cwd := dir
	for l := range bytes.Lines(b) { // a line of any length
		op, arg, ok := strings.Cut(strings.TrimSuffix(string(l), "\n"), " ")
		if !ok {
			continue
		}
		switch op {
		case "getenv":
			if !skipEnv[arg] && !strings.HasPrefix(arg, "GOMUTATOR_") {
				reads["env:"+arg] = true
			}
		case "open", "stat", "chdir":
			raw := arg
			if !filepath.IsAbs(raw) {
				raw = cwd + string(filepath.Separator) + raw
			}
			p := filepath.Clean(raw)
			// A ".." after a link names the parent of where the link leads,
			// as the OS resolves it, not the link's: Clean would name another
			// file. Such a path is kept as the test named it, for readHash to
			// open as the test did (as the links are then); where it leads
			// now decides whether it is left out.
			named := "" // the key's path, where not where it leads
			if slices.Contains(strings.Split(filepath.ToSlash(arg), "/"), "..") {
				real, err := filepath.EvalSymlinks(raw)
				if clean, _ := filepath.EvalSymlinks(p); err == nil && real != clean {
					p, named = real, raw
				}
			}
			if op == "chdir" {
				cwd = p
				continue
			}
			// A stat sees that a directory is one, not what it holds.
			kind := map[string]string{"open": "file:", "stat": "stat:"}[op]
			// The module's files count even where the module is under a
			// directory skipped (a module in the temporary directory).
			if r, ok := relTo(roots, p); ok {
				if !under(filepath.Join(e.root, r), inner) {
					reads[kind+cmp.Or(named, filepath.ToSlash(r))] = true
				}
				continue
			}
			if !under(p, skipDirs) {
				reads[kind+cmp.Or(named, p)] = true
			}
		}
	}
	return reads, true
}

// setReadDirs sets, once a run, the directories testLogReads takes the
// reads against: the module's root, the directories left out, and those of
// them inside the module (the cache, a TMPDIR there); for each worker, its
// temporary directories (workerTemp), which only its tests' logs leave out.
// Each also as its links resolve ("" where it does not: under and relTo skip
// it).
func (e *engine) setReadDirs() {
	real, _ := filepath.EvalSymlinks(e.root)
	e.readRoots = []string{e.root, real}
	resolved := func(dirs []string) (all, inner []string) {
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
	e.readSkip, e.readInner = resolved([]string{e.cache, e.goroot, e.modCache, "/dev", "/proc", "/sys"})
	n := max(e.cfg.Jobs, 1)
	e.readTemp, e.readTempInner = make([][]string, n), make([][]string, n)
	for w := range n {
		e.readTemp[w], e.readTempInner[w] = resolved(workerTemp(e.workerEnv(w)))
	}
}

// workerTemp returns the temporary directories of a process with
// environment env: the one os.TempDir gives it (on Unix TMPDIR, or /tmp
// where it is empty; on Windows TMP, TEMP, or USERPROFILE), and GOTMPDIR,
// where the go commands it runs make theirs. Of each variable the last
// value counts (--worker-env after the engine's): one it replaced is no
// temporary directory, and what the tests read there counts.
func workerTemp(env []string) []string {
	last := map[string]string{}
	for _, kv := range env {
		name, v, _ := strings.Cut(kv, "=")
		last[name] = v
	}
	var temp string
	if runtime.GOOS == "windows" {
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
func (e *engine) readHash(key string) string {
	kind, name, _ := strings.Cut(key, ":")
	if kind == "env" {
		for _, v := range slices.Backward(e.env) {
			if v, ok := strings.CutPrefix(v, name+"="); ok {
				return hashStrings(v)
			}
		}
		return "unset"
	}
	p := filepath.FromSlash(name)
	if !filepath.IsAbs(p) {
		p = filepath.Join(e.root, p)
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
