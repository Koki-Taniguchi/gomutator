package engine

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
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

// testLogReads parses a test log written in dir: the files the tests opened
// (file:) or stat'ed (stat:) and the environment variables they read (env:),
// as keys for readHash. Temporary directories, the cache, GOROOT, the module
// cache (its files change with the module versions) and the runtime's own
// variables are left out. A path can be named through a symbolic link or
// after it (filepath.EvalSymlinks: /var and /private/var on macOS): both
// count.
func (e *engine) testLogReads(path, dir string) map[string]bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	skipDirs := []string{e.cache, e.goroot, e.modCache, os.TempDir(), "/dev", "/proc", "/sys"}
	if d := os.Getenv("GOTMPDIR"); d != "" {
		skipDirs = append(skipDirs, d)
	}
	// "" where a path cannot be resolved: under and relTo skip it.
	real, _ := filepath.EvalSymlinks(e.root)
	roots := []string{e.root, real}
	for _, d := range slices.Clone(skipDirs) {
		real, _ := filepath.EvalSymlinks(d)
		skipDirs = append(skipDirs, real)
	}
	var inner []string // those inside the module (the cache, a TMPDIR there)
	for _, d := range skipDirs {
		if r, ok := relTo(roots, d); ok && r != "." {
			inner = append(inner, filepath.Join(e.root, r))
		}
	}
	skipEnv := map[string]bool{"TMPDIR": true, "GOTMPDIR": true, "TMP": true, "TEMP": true}
	for _, kv := range e.cfg.WorkerEnv {
		name, _, _ := strings.Cut(kv, "=")
		skipEnv[name] = true
	}
	reads := map[string]bool{}
	cwd := dir
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		op, arg, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			continue
		}
		switch op {
		case "getenv":
			if !skipEnv[arg] && !strings.HasPrefix(arg, "GOMUTATOR_") {
				reads["env:"+arg] = true
			}
		case "open", "stat", "chdir":
			p := arg
			if !filepath.IsAbs(p) {
				p = filepath.Join(cwd, p)
			}
			p = filepath.Clean(p)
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
					reads[kind+filepath.ToSlash(r)] = true
				}
				continue
			}
			if !under(p, skipDirs) {
				reads[kind+p] = true
			}
		}
	}
	return reads
}

// relTo returns p relative to the first of roots (absolute, or "") it is in.
func relTo(roots []string, p string) (string, bool) {
	for _, root := range roots {
		if r, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(r, "..") { // Rel("", p) fails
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
// content, a directory's names.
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
	st, err := os.Stat(p)
	switch {
	case err != nil:
		return "missing"
	case st.IsDir() && kind == "stat":
		return "dir"
	case st.IsDir():
		ents, _ := os.ReadDir(p)
		names := []string{"dir"}
		for _, de := range ents {
			names = append(names, de.Name())
		}
		return hashStrings(names...)
	}
	h, err := e.fileHash(p)
	if err != nil {
		return "unreadable"
	}
	return h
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
