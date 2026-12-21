package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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

var errLine = regexp.MustCompile(`^(.+?\.go):(\d+):(\d+): (.*)$`)

// build builds the test binaries of pkgs (import paths, sorted) with the
// overlay. A site that does not compile is left out and its mutants are
// reported as compile errors; the packages are then instrumented again and
// rebuilt.
func (e *engine) build(ctx context.Context, pkgs []string) (map[string]string, error) {
	start := time.Now()
	defer func() { e.result.Timing.Build += time.Since(start) }()
	bins := map[string]string{}
	todo := pkgs
	for attempt := 0; len(todo) > 0; attempt++ {
		if attempt > 0 {
			e.logf("rebuilding %d test binaries without the sites that did not compile", len(todo))
		} else {
			e.logf("building %d test binaries", len(todo))
		}
		var output, other bytes.Buffer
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
			args := []string{"test", "-c", "-json", "-vet=off", "-overlay=" + filepath.Join(e.cache, "overlay.json"), "-o", dir + string(filepath.Separator)}
			args = append(args, e.allErrors()...)
			if e.cfg.Tags != "" {
				args = append(args, "-tags", e.cfg.Tags)
			}
			stdout, stderr, err := e.goRun(ctx, append(args, batch...)...)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err != nil {
				failed, err := failedBuildOutput(stdout)
				if err != nil {
					return nil, fmt.Errorf("go test -c output: %w\n%s", err, stderr)
				}
				output.WriteString(failed)
				other.Write(stderr) // early go command errors, never site diagnostics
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
		if attempt >= 8 || output.Len() == 0 {
			return nil, fmt.Errorf("cannot build test binaries:\n%s%s", output.String(), other.String())
		}
		if err := e.disableFailingSites(ctx, output.String()); err != nil {
			return nil, fmt.Errorf("%w%s", err, other.String())
		}
		todo = failed
	}
	return bins, nil
}

// failedBuildOutput joins the output events of each failed build action
// (go help buildjson). Successful packages can print lines with compiler
// positions too, e.g. inlining decisions under -gcflags=-m. The full id
// distinguishes a package from the same package built for a test.
func failedBuildOutput(stdout []byte) (string, error) {
	byID := map[string]*strings.Builder{}
	var failed strings.Builder
	dec := json.NewDecoder(bytes.NewReader(stdout))
	for {
		var event struct{ Action, ImportPath, Output string }
		if err := dec.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			return "", err
		}
		id := event.ImportPath
		switch event.Action {
		case "build-output":
			if byID[id] == nil {
				byID[id] = new(strings.Builder)
			}
			byID[id].WriteString(event.Output)
		case "build-fail":
			if b := byID[id]; b != nil {
				failed.WriteString(b.String())
				delete(byID, id)
			}
		}
	}
	return failed.String(), nil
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
// disables them and instruments the packages again, into the files the
// overlay already names.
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
			// Instrumented in an earlier run: instrument again to map the
			// error (the package's files then have their results).
			if err := e.instrumentPkgs(ctx, []*pkgData{d}, nil); err != nil {
				return err
			}
			e.indexScopes()
			fs = e.fileByRel[at.rel]
		}
		// The sites in the output are those not disabled.
		keys := fs.result.SitesAt(at.line, at.col)
		for _, k := range keys {
			// One error can cause several more at the same site. Keep
			// the first diagnostic, without the overlay's file position.
			if _, seen := e.next.CompileErrors[k]; !seen {
				e.next.CompileErrors[k] = at.message
			}
		}
		if len(keys) > 0 {
			found = true
			touched[d.list.ImportPath] = d
		}
	}
	if !found {
		return fmt.Errorf("cannot build test binaries:\n%s", output)
	}
	var rebuild []*pkgData
	for _, ip := range slices.Sorted(maps.Keys(touched)) {
		rebuild = append(rebuild, touched[ip])
	}
	if err := e.instrumentPkgs(ctx, rebuild, nil); err != nil {
		return err
	}
	for _, d := range rebuild {
		e.setPkgState(d)
	}
	e.indexScopes()
	return nil // the same files are replaced: the overlay stands
}

// allErrors returns the -gcflags that make the compiler report every error
// in the instrumented modules' packages (-e; it stops after ten), so that one
// rebuild leaves out every site that does not compile. None when GOFLAGS (as
// go env has it: the environment's, or go's configuration file's) has
// -gcflags of its own, which a -gcflags for the same packages would replace.
func (e *engine) allErrors() []string {
	if strings.Contains(e.goFlags, "-gcflags") {
		return nil
	}
	mods := map[string]struct{}{}
	for _, d := range e.pkgs {
		if d.target { // of the main module (listPkg.main): it has one
			mods[d.list.Module.Path] = struct{}{}
		}
	}
	var flags []string
	for _, m := range slices.Sorted(maps.Keys(mods)) {
		flags = append(flags, "-gcflags="+m+"/...=-e")
	}
	return flags
}

// errorAt holds the first line of a compiler diagnostic and its position.
type errorAt struct {
	rel       string
	line, col int
	message   string
}

// compileErrors returns where the errors in the output of go test -c are.
// The compiler names a file relative to the module root, or absolute, and an
// overlaid file by its replacement in the cache's overlay directory.
func (e *engine) compileErrors(output string) []errorAt {
	overlay := filepath.Join(e.cache, "overlay") + string(filepath.Separator)
	// cmd/go shortens the working directory to "." even when the
	// prefix ends mid-component (cmd/go/internal/work.replacePrefix).
	// With root /p and cache /p-cache it prints .-cache/overlay/...
	var shortOverlay string
	if suffix, ok := strings.CutPrefix(overlay, e.root); ok && !strings.HasPrefix(suffix, string(filepath.Separator)) {
		shortOverlay = "." + suffix
	}
	var out []errorAt
	for line := range strings.SplitSeq(output, "\n") {
		m := errLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		file := filepath.Clean(m[1])
		if !filepath.IsAbs(file) {
			if shortOverlay != "" && strings.HasPrefix(file, shortOverlay) {
				file = overlay + strings.TrimPrefix(file, shortOverlay)
			} else {
				file = filepath.Join(e.root, file)
			}
		}
		rel := e.rel(file)
		if r, ok := strings.CutPrefix(file, overlay); ok {
			rel = relOfOverlay(r)
		}
		ln, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		out = append(out, errorAt{rel, ln, col, m[4]})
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
