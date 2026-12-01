package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// binaryName is the file name go test -c -o dir/ gives a package's test
// binary.
func binaryName(ip string) string {
	elem := path.Base(ip)
	if m := regexp.MustCompile(`^v[0-9]+$`).MatchString(elem); m && strings.Contains(ip, "/") {
		elem = path.Base(path.Dir(ip))
	}
	if runtime.GOOS == "windows" {
		return elem + ".test.exe"
	}
	return elem + ".test"
}

var errLine = regexp.MustCompile(`^(\S+?\.go):(\d+):(\d+): (.*)$`)

// build builds the test binaries of pkgs (import paths) with the overlay. A
// site that does not compile is left out and its mutants are reported as
// compile errors; the packages are then instrumented again and rebuilt.
func (e *engine) build(ctx context.Context, pkgs []string) (map[string]string, error) {
	start := time.Now()
	defer func() { e.result.Timing.Build += time.Since(start) }()
	bins := map[string]string{}
	todo := append([]string(nil), pkgs...)
	sort.Strings(todo)
	for attempt := 0; len(todo) > 0; attempt++ {
		if attempt > 0 {
			e.logf("rebuilding %d test binaries without the sites that did not compile", len(todo))
		} else {
			e.logf("building %d test binaries", len(todo))
		}
		var output bytes.Buffer
		for i, batch := range batches(todo) {
			dir := filepath.Join(e.cache, "bin", "tmp", strconv.Itoa(i))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
			for _, ip := range batch {
				if err := os.Remove(filepath.Join(dir, binaryName(ip))); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return nil, err
				}
			}
			args := []string{"test", "-c", "-vet=off", "-overlay=" + filepath.Join(e.cache, "overlay.json"), "-o", dir + string(filepath.Separator)}
			args = append(args, e.allErrors()...)
			if e.cfg.Tags != "" {
				args = append(args, "-tags", e.cfg.Tags)
			}
			stdout, stderr, _ := e.goRun(ctx, append(args, batch...)...) // what did not build is told by the binaries missing
			output.Write(stdout)
			output.Write(stderr)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Each binary moves to a directory of its own package, so that a
			// later build of a package with the same binary name (another
			// batch, a rebuild, the build before the mutant runs) cannot
			// replace it.
			for _, ip := range batch {
				p := filepath.Join(dir, binaryName(ip))
				if _, err := os.Stat(p); err != nil {
					continue
				}
				dst := filepath.Join(e.cache, "bin", hashStrings(ip), binaryName(ip))
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return nil, err
				}
				if err := os.Rename(p, dst); err != nil {
					return nil, err
				}
				bins[ip] = dst
			}
		}
		var failed []string
		for _, ip := range todo {
			if _, ok := bins[ip]; !ok {
				failed = append(failed, ip)
			}
		}
		if len(failed) == 0 {
			break
		}
		if attempt >= 8 {
			return nil, fmt.Errorf("cannot build test binaries:\n%s", output.String())
		}
		if err := e.disableFailingSites(ctx, output.String()); err != nil {
			return nil, err
		}
		todo = failed
	}
	return bins, nil
}

// batches splits pkgs into the fewest go test -c runs, in order, such that
// no two packages of a run have test binaries of the same file name (they
// would be written to the same path).
func batches(pkgs []string) [][]string {
	var out [][]string
	var names []map[string]bool
	for _, ip := range pkgs {
		i := slices.IndexFunc(names, func(n map[string]bool) bool { return !n[binaryName(ip)] })
		if i < 0 {
			i = len(out)
			out = append(out, nil)
			names = append(names, map[string]bool{})
		}
		out[i] = append(out[i], ip)
		names[i][binaryName(ip)] = true
	}
	return out
}

// disableFailingSites maps compiler errors in instrumented files to sites,
// disables them and instruments the packages again.
func (e *engine) disableFailingSites(ctx context.Context, output string) error {
	touched := map[string]*pkgData{}
	found := false
	for _, at := range e.compileErrors(output) {
		fs := e.fileByRel[at.rel]
		if fs == nil {
			continue
		}
		d := e.pkgOfFile(at.rel)
		if fs.result == nil {
			// Instrumented in an earlier run: instrument again to map the error.
			if err := e.instrumentPkgs(ctx, []*pkgData{d}); err != nil {
				return err
			}
			e.indexScopes()
			fs = e.fileByRel[at.rel]
			if fs == nil || fs.result == nil {
				continue
			}
		}
		keys := fs.result.SitesAt(at.line, at.col)
		for _, k := range keys {
			if !e.disabled[k] {
				e.disabled[k] = true
				found = true
			}
		}
		if len(keys) > 0 {
			touched[d.list.ImportPath] = d
		}
	}
	if !found {
		return fmt.Errorf("cannot build test binaries:\n%s", output)
	}
	for _, d := range touched {
		if err := e.instrumentPkgs(ctx, []*pkgData{d}); err != nil {
			return err
		}
		e.setPkgState(d)
	}
	e.indexScopes()
	return e.writeOverlay()
}

// allErrors returns the -gcflags that make the compiler report every error
// in the instrumented modules' packages (-e; it stops after ten), so that one
// rebuild leaves out every site that does not compile. None when GOFLAGS has
// -gcflags of its own, which a -gcflags for the same packages would replace.
func (e *engine) allErrors() []string {
	for _, kv := range e.env {
		if v, ok := strings.CutPrefix(kv, "GOFLAGS="); ok && strings.Contains(v, "-gcflags") {
			return nil
		}
	}
	mods := map[string]bool{}
	for _, d := range e.pkgs {
		if d.target && d.list.Module != nil {
			mods[d.list.Module.Path] = true
		}
	}
	var flags []string
	for _, m := range slices.Sorted(maps.Keys(mods)) {
		flags = append(flags, "-gcflags="+m+"/...=-e")
	}
	return flags
}

// errorAt is where a compiler error is: a file relative to the module root,
// a line and a column.
type errorAt struct {
	rel       string
	line, col int
}

// compileErrors returns where the errors in the output of go test -c are.
// The compiler names a file relative to the module root, or absolute, and an
// overlaid file by its replacement in the cache's overlay directory.
func (e *engine) compileErrors(output string) []errorAt {
	var out []errorAt
	for line := range strings.SplitSeq(output, "\n") {
		m := errLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		file := m[1]
		if !filepath.IsAbs(file) {
			file = filepath.Join(e.root, file)
		}
		rel := e.rel(file)
		if r, ok := strings.CutPrefix(file, filepath.Join(e.cache, "overlay")+string(filepath.Separator)); ok {
			rel = relOfOverlay(r)
		}
		ln, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		out = append(out, errorAt{rel, ln, col})
	}
	return out
}

func (e *engine) pkgOfFile(rel string) *pkgData {
	dir := path.Dir(rel)
	for _, ip := range e.order {
		d := e.pkgs[ip]
		if e.rel(d.list.Dir) == dir {
			return d
		}
	}
	return nil
}
