package engine

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// embedFields are the go list fields of what a package embeds.
const embedFields = "EmbedPatterns,EmbedFiles,TestEmbedPatterns,TestEmbedFiles,XTestEmbedPatterns,XTestEmbedFiles"

// ownEmbedded stops the run when a //go:embed pattern of a package takes in
// a file of the overlay: one gomutator adds for the runs (the test files
// with the host's import and TestMain, the host in _gomutatorhost, the file
// of a package's variables, a command's file with the call of Sys, the
// runtime), or a test file it replaces with its instrumented copy. The
// tests would find in their embed.FS, or in the variable, what go test does
// not embed, and a mutant that only shows there would be decided otherwise
// than by go test. (The Go files of a package to mutate that are embedded
// keep their content: readPackages leaves the package as it is.)
//
// The packages asked about: those of the run that embed something, for what
// the run builds of them (the package, and the tests of the ones it
// tests). Where a test binary may start a process (commands), which can
// build any package under the overlay (go run, go build, go test), also
// every package whose patterns can see a file of the overlay — one in the
// file's directory or in a directory above it, in the file's module — for
// all it embeds, its tests' too: a command outside the packages given that
// gets the call of Sys, a package above the ones mutated (Codex review 24,
// 4: only the packages of the run were asked about).
//
// The go command says what the patterns take in under the overlay, by its
// own rules (the names a directory's walk leaves out, all:, the modules
// below); the lists of the packages as they are, read before, do not hold
// the files added. Only asked when a package embeds something.
func (e *engine) ownEmbedded(ctx context.Context) error {
	tags := func(args ...string) []string {
		if e.cfg.Tags != "" {
			args = append(args, "-tags", e.cfg.Tags)
		}
		return args
	}
	ask := map[string]bool{} // directories
	for _, ip := range e.order {
		if p := e.pkgs[ip].list; len(p.EmbedFiles)+len(p.TestEmbedFiles)+len(p.XTestEmbedFiles) > 0 {
			ask[p.Dir] = true
		}
	}
	wide := slices.ContainsFunc(e.order, func(ip string) bool { return e.pkgs[ip].commands })
	if wide {
		dirs := e.overlayDirs()
		if len(dirs) > 0 {
			// Without the overlay, whose directories need not all be there;
			// -find: the patterns are read from the files, no import is.
			list, err := e.goList(ctx, append(tags("-find", "-json=ImportPath,Dir,EmbedPatterns,TestEmbedPatterns,XTestEmbedPatterns"), dirs...)...)
			if err != nil {
				return err
			}
			for _, p := range list {
				if p.Dir != "" && len(p.EmbedPatterns)+len(p.TestEmbedPatterns)+len(p.XTestEmbedPatterns) > 0 {
					ask[p.Dir] = true
				}
			}
		}
	}
	if len(ask) == 0 {
		return nil
	}
	dirs := make([]string, 0, len(ask))
	for d := range ask {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	list, err := e.goList(ctx, append(tags("-overlay="+filepath.Join(e.cache, "overlay.json"), "-test", "-json=ImportPath,Dir,GoFiles,ForTest,"+embedFields), dirs...)...)
	if err != nil {
		return err
	}
	for _, p := range list {
		if p.ForTest != "" || p.testMain() { // the rows of the test binaries
			continue
		}
		d := e.pkgs[p.ImportPath]
		if d == nil && !wide {
			continue
		}
		before := [3][]string{}
		if d != nil {
			before = [3][]string{d.list.EmbedFiles, d.list.TestEmbedFiles, d.list.XTestEmbedFiles}
		}
		for i, k := range []struct{ patterns, files []string }{
			{p.EmbedPatterns, p.EmbedFiles},
			{p.TestEmbedPatterns, p.TestEmbedFiles},
			{p.XTestEmbedPatterns, p.XTestEmbedFiles},
		} {
			if !wide && len(before[i]) == 0 {
				continue // the tests of a package that is only a dependency are not built
			}
			var ours []string
			for _, f := range k.files {
				if e.overlay[filepath.Join(p.Dir, filepath.FromSlash(f))] != "" {
					ours = append(ours, f)
				}
			}
			if len(ours) == 0 {
				continue
			}
			file := filepath.Join(p.Dir, filepath.FromSlash(ours[0]))
			what := "which gomutator adds for the runs"
			if fileExists(file) {
				what = "which the runs build from gomutator's instrumented copy"
			}
			more := ""
			if len(ours) > 1 {
				more = fmt.Sprintf(" (and %d more)", len(ours)-1)
			}
			who, advice := "the tests", ", or leave the package out of the run"
			if d == nil || len(before[i]) == 0 {
				who, advice = "a process the tests start that builds it", ""
			}
			return fmt.Errorf("%s: the //go:embed pattern %s takes in %s, %s%s: %s would not find embedded what go test embeds; name the files to embed in the pattern%s",
				p.ImportPath, embedPattern(k.patterns, ours[0]), e.rel(file), what, more, who, advice)
		}
	}
	return nil
}

// overlayDirs returns the directories whose packages can embed a file of
// the overlay: a pattern names files of the package's directory and below,
// in its module, so they are each file's directory and those above it up to
// the root of its module (the first with a go.mod). Those that are there
// without the overlay only: the others (the host's, the runtime's) hold no
// package of the module's.
func (e *engine) overlayDirs() []string {
	seen := map[string]bool{}
	var dirs []string
	for file := range e.overlay {
		for dir := filepath.Dir(file); !seen[dir]; dir = filepath.Dir(dir) {
			seen[dir] = true
			if !fileExists(dir) {
				continue
			}
			dirs = append(dirs, dir)
			if fileExists(filepath.Join(dir, "go.mod")) || dir == filepath.Dir(dir) {
				break
			}
		}
	}
	slices.Sort(dirs)
	return dirs
}

// embedPattern returns the pattern among patterns that takes in file, a
// path under the package's directory that the go command has among the
// embedded files: the first that matches it or a directory above it.
func embedPattern(patterns []string, file string) string {
	for _, pat := range patterns {
		glob := strings.TrimPrefix(pat, "all:")
		for p := file; p != "."; p = path.Dir(p) {
			if ok, _ := path.Match(glob, p); ok {
				return pat
			}
		}
	}
	return strings.Join(patterns, " ")
}
