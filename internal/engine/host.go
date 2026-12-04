package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// linkPrefix is the prefix of the symbols of the package whose import path
// is s: cmd/internal/objabi's PathToPrefix, which the compiler names a
// package's symbols by. Control characters, the space, '%', '"' and the
// bytes from 0x7f on become %xx everywhere, and the dot in the last element
// of the path only ("q.v2" is "q%2ev2", "q.v2/a" is itself).
func linkPrefix(s string) string {
	const hex = "0123456789abcdef"
	slash := strings.LastIndex(s, "/")
	var b []byte
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c == '.' && i > slash || c == '%' || c == '"' || c >= 0x7f {
			b = append(b, '%', hex[c>>4], hex[c&0xf])
		} else {
			b = append(b, c)
		}
	}
	return string(b)
}

// initSym names the init task of the package whose import path is ip. The
// linker initializes, of the packages whose imports are initialized, the
// one whose init task has the least name (cmd/link/internal/ld,
// inittask.go: a heap ordered by the symbols' names): the order of the
// packages is the order of these names, not of the import paths.
func initSym(ip string) string { return linkPrefix(ip) + "..inittask" }

// rowBase returns the import path a row of go list -test is compiled under:
// p for "p [q.test]", the row itself without a variant.
func rowBase(row string) string {
	base, _, _ := strings.Cut(row, " [")
	return base
}

// pickHost picks, of the candidate import paths cands of a host that the
// package of import path w is given to import, the one that leaves the
// packages linked with it (linked: their import paths) in the order of
// their initialization: the index of the first whose init task sorts before
// w's, else of the first with no linked package between w's and its own;
// -1 if there is none.
//
// The host waits only for packages w waits for already, and nothing but w
// waits for it: it is ready as soon as w is, and all that changes is the
// moment the linker would take w, the least of the ready ones, and finds it
// waiting for the host. If the host is the least then (it sorts before w,
// or nothing that could be ready sorts between them), it is taken, and w
// right after it, before all the others as it was; a package between the
// two would go first (spec/GomutatorSpec/InitOrder.lean, host_between).
// Whether a linked package has an init task, and is ready then, is not
// known here: any between the two counts.
func pickHost(w string, cands, linked []string) int {
	ws := initSym(w)
	for i, c := range cands {
		if initSym(c) < ws {
			return i
		}
	}
	for i, c := range cands {
		cs := initSym(c)
		if !slices.ContainsFunc(linked, func(y string) bool {
			ys := initSym(y)
			return ws < ys && ys < cs
		}) {
			return i
		}
	}
	return -1
}

// hostPlace is where the host of a tested package goes, and which of its
// two test packages imports it.
type hostPlace struct {
	dir  string // the host's directory, which the overlay adds
	path string // its import path
	pkg  string // the name of the test package that imports it
	// newExt: the importer is an external test package gomutator makes (the
	// package has none, and nothing the binary links has its import path).
	newExt bool
}

// placeHosts decides, for every tested package, where its host goes and
// which test package imports it (placeHost), and fails if a place is taken.
// It is called at every run, before any verdict is reused: a directory with
// the host's name that was added since the last run stops this one too.
func (e *engine) placeHosts(ctx context.Context) error {
	var mods []*listModule
	var checkPaths []string
	seenPath := map[string]bool{}
	if e.rtImport != "" {
		seenPath[e.rtImport] = true
		checkPaths = append(checkPaths, e.rtImport)
	}
	for _, ip := range e.order {
		d := e.pkgs[ip]
		if !d.tested() {
			continue
		}
		h, err := e.placeHost(d)
		if err != nil {
			return err
		}
		if fileExists(h.dir) {
			return fmt.Errorf("%s already exists in %s; gomutator needs that directory name for its runtime", filepath.Base(h.dir), filepath.Dir(h.dir))
		}
		if _, ok := e.pkgs[h.path]; ok {
			return fmt.Errorf("%s: a package has the import path %s, which gomutator needs for its runtime", ip, h.path)
		}
		// Another module of the workspace can own the import path too, from
		// another directory: the go command would find the package twice.
		if e.goWork != "" {
			if mods == nil {
				if mods, err = e.workModules(ctx); err != nil {
					return err
				}
			}
			for _, m := range mods {
				own := d.list.Module != nil && m.Path == d.list.Module.Path
				if rest, ok := strings.CutPrefix(h.path, m.Path); !own && ok && (rest == "" || rest[0] == '/') && fileExists(filepath.Join(m.Dir, filepath.FromSlash(rest))) {
					return fmt.Errorf("%s already exists in the module %s of the workspace (%s); gomutator needs that import path for its runtime", h.path, m.Path, m.Dir)
				}
			}
		}
		d.host = h
		if !seenPath[h.path] {
			seenPath[h.path] = true
			checkPaths = append(checkPaths, h.path)
		}
	}
	// Another module in the build list (a required or replaced module, or a
	// vendored dependency) can also own the runtime's or a host's import path
	// even when no package of the run imports it yet: the overlay would then
	// cause an ambiguous import. Check all reserved paths in one read-only
	// batched go list -find before any verdict is reused (Codex review 24, 12;
	// review 25, 3 & 8).
	if len(checkPaths) > 0 && e.goRun != nil {
		args := []string{e.readonlyModFlag(), "-find", "-json=ImportPath,Dir,Module,Error"}
		if e.cfg.Tags != "" {
			args = append(args, "-tags", e.cfg.Tags)
		}
		list, err := e.goList(ctx, append(args, checkPaths...)...)
		if err != nil {
			return err
		}
		for _, p := range list {
			if p.Dir == "" {
				continue
			}
			where := p.Dir
			if p.Module != nil && p.Module.Path != "" {
				where = fmt.Sprintf("module %s (%s)", p.Module.Path, p.Dir)
			}
			return fmt.Errorf("%s already exists in %s; gomutator needs that import path for its runtime", p.ImportPath, where)
		}
	}
	return nil
}

// readonlyModFlag returns the -mod flag for reserved-path collision queries so
// GOFLAGS=-mod=mod cannot download unused modules or rewrite go.mod/go.sum
// (Codex review 25, 3), while preserving vendor mode when active.
func (e *engine) readonlyModFlag() string {
	mode := ""
	if words, err := splitQuoted(e.goFlags); err == nil {
		for _, w := range words {
			if !strings.HasPrefix(w, "-") {
				continue
			}
			name, val, hasVal := strings.Cut(strings.TrimPrefix(w[1:], "-"), "=")
			if name == "mod" && hasVal {
				mode = val
			}
		}
	}
	if mode == "vendor" {
		return "-mod=vendor"
	}
	inWork := e.goWork != ""
	vendorRoot := e.root
	if inWork {
		vendorRoot = filepath.Dir(e.goWork)
	}
	if mode == "" && vendorRoot != "" {
		modTxt := filepath.Join(vendorRoot, "vendor", "modules.txt")
		if fileExists(modTxt) && modulesTextIsForWorkspace(modTxt) == inWork {
			return "-mod=vendor"
		}
	}
	return "-mod=readonly"
}

// modulesTextIsForWorkspace reports whether vendor/modules.txt was generated
// by `go work vendor` (a leading "## ...; workspace" annotation), matching
// cmd/go/internal/modload/init.go (Codex review 26, 2).
func modulesTextIsForWorkspace(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	var buf [512]byte
	n, _ := f.Read(buf[:])
	line, _, _ := strings.Cut(string(buf[:n]), "\n")
	if annotations, ok := strings.CutPrefix(line, "## "); ok {
		for entry := range strings.SplitSeq(annotations, ";") {
			if strings.TrimSpace(entry) == "workspace" {
				return true
			}
		}
	}
	return false
}

// workModules returns the modules of the workspace.
func (e *engine) workModules(ctx context.Context) ([]*listModule, error) {
	out, stderr, err := e.goRun(ctx, "list", "-m", "-json")
	if err != nil {
		return nil, fmt.Errorf("go list -m: %v\n%s", err, stderr)
	}
	var mods []*listModule
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var m listModule
		if err := dec.Decode(&m); errors.Is(err, io.EOF) {
			return mods, nil
		} else if err != nil {
			return nil, fmt.Errorf("go list -m output: %v", err)
		}
		mods = append(mods, &m)
	}
}

// placeHost returns where the host of the tested package d goes.
//
// The test package that imports it: the external one, which only the test
// binary's main imports. A new one changes nothing in the order Go
// initializes the other packages in (InitOrder.lean, added_kept); gomutator
// makes it unless the package has one, or a package the binary links has its
// import path (a directory named p_test beside p, which p's tests import).
// One that exists must import already, directly or not, all the host
// imports: an import it lacked would have it wait for packages it was
// initialized before. Failing that, the package's own tests, under the same
// condition (they import os, so the package has an init task already, and
// its importers wait for it as they did).
//
// The directory: _gomutatorhost in the package's, or _gomutatorhost_<name>
// beside it (not for the root of a module, which has nothing beside it in
// the module); the go command leaves both out of ./... . A new external
// test package takes the first; an importer that exists, the one pickHost
// picks.
func (e *engine) placeHost(d *pkgData) (*hostPlace, error) {
	ip := d.list.ImportPath
	linked := make([]string, 0, len(e.testDeps[ip]))
	for _, row := range e.testDeps[ip] {
		linked = append(linked, rowBase(row))
	}
	cands := []*hostPlace{{dir: filepath.Join(d.list.Dir, hostDirName), path: ip + "/" + hostDirName}}
	if d.list.Module != nil && ip != d.list.Module.Path && strings.Contains(ip, "/") {
		name := hostDirName + "_" + path.Base(ip)
		cands = append(cands, &hostPlace{dir: filepath.Join(filepath.Dir(d.list.Dir), name), path: path.Dir(ip) + "/" + name})
	}
	paths := make([]string, len(cands))
	for i, c := range cands {
		paths[i] = c.path
	}
	ext := len(d.list.XTestGoFiles) > 0
	if !ext && !slices.Contains(linked, ip+"_test") {
		cands[0].pkg, cands[0].newExt = d.list.Name+"_test", true
		return cands[0], nil
	}
	var w, pkg string
	switch {
	case ext && containsAll(e.variantDeps[ip+"_test ["+ip+".test]"], rtsrc.HostImports):
		w, pkg = ip+"_test", d.list.Name+"_test"
	case len(d.list.TestGoFiles) > 0 && containsAll(e.variantDeps[ip+" ["+ip+".test]"], rtsrc.HostImports):
		w, pkg = ip, d.list.Name
	case ext:
		return nil, fmt.Errorf("%s: no test package can import gomutator's runtime for the tests without changing the order in which the packages are initialized: it imports %s, and neither the external test package nor the package's tests import all of them already, directly or not (fmt or testing bring them all)", ip, strings.Join(rtsrc.HostImports, ", "))
	default:
		return nil, fmt.Errorf("%s: no test package can import gomutator's runtime for the tests: a package the tests link has the import path of a new external test package (%s_test), and the package's tests do not import already, directly or not, all the runtime imports (%s; fmt or testing bring them all)", ip, ip, strings.Join(rtsrc.HostImports, ", "))
	}
	i := pickHost(w, paths, linked)
	if i < 0 {
		return nil, fmt.Errorf("%s: gomutator's runtime for the tests would change the order in which the packages are initialized: a package the tests link sorts between %s and each place for it (%s)", ip, w, strings.Join(paths, ", "))
	}
	cands[i].pkg = pkg
	return cands[i], nil
}
