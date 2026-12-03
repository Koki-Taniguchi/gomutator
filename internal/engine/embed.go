package engine

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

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
// The go command says what the patterns take in under the overlay, by its
// own rules (the names a directory's walk leaves out, all:, the modules
// below); the lists of the packages as they are, read before, do not hold
// the files added. Only asked when a package embeds something.
func (e *engine) ownEmbedded(ctx context.Context) error {
	var ask []string
	for _, ip := range e.order {
		if p := e.pkgs[ip].list; len(p.EmbedFiles)+len(p.TestEmbedFiles)+len(p.XTestEmbedFiles) > 0 {
			ask = append(ask, ip)
		}
	}
	if len(ask) == 0 {
		return nil
	}
	args := []string{"-overlay=" + filepath.Join(e.cache, "overlay.json"), "-test", "-json=ImportPath,Dir,EmbedPatterns,EmbedFiles,TestEmbedPatterns,TestEmbedFiles,XTestEmbedPatterns,XTestEmbedFiles"}
	if e.cfg.Tags != "" {
		args = append(args, "-tags", e.cfg.Tags)
	}
	list, err := e.goList(ctx, append(args, ask...)...)
	if err != nil {
		return err
	}
	for _, p := range list {
		d := e.pkgs[p.ImportPath] // not the rows of the test binaries
		if d == nil {
			continue
		}
		for _, k := range []struct{ patterns, files, before []string }{
			{p.EmbedPatterns, p.EmbedFiles, d.list.EmbedFiles},
			{p.TestEmbedPatterns, p.TestEmbedFiles, d.list.TestEmbedFiles},
			{p.XTestEmbedPatterns, p.XTestEmbedFiles, d.list.XTestEmbedFiles},
		} {
			if len(k.before) == 0 {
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
			return fmt.Errorf("%s: the //go:embed pattern %s takes in %s, %s%s: the tests would not find embedded what go test embeds; name the files to embed in the pattern, or leave the package out of the run",
				p.ImportPath, embedPattern(k.patterns, ours[0]), e.rel(file), what, more)
		}
	}
	return nil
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
