package engine

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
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
	var wideDirs []string
	if wide {
		wideDirs = e.overlayDirs()
		if len(wideDirs) > 0 {
			// Without the overlay, whose directories need not all be there;
			// -find: the patterns are read from the files, no import is.
			list, err := e.goList(ctx, append(tags("-find", "-json=ImportPath,Dir,EmbedPatterns,TestEmbedPatterns,XTestEmbedPatterns"), wideDirs...)...)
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
	if len(ask) > 0 {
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
	}
	if wide && len(wideDirs) > 0 {
		if err := e.checkIgnoredEmbeds(wideDirs); err != nil {
			return err
		}
	}
	return nil
}

// checkIgnoredEmbeds scans //go:embed directives in Go files of wideDirs
// (including files left out of the parent build by build tags or OS/arch
// suffixes) so a child running with other tags cannot silently embed a file
// gomutator added or replaced in the overlay (Codex review 25, 6).
func (e *engine) checkIgnoredEmbeds(dirs []string) error {
	fset := token.NewFileSet()
	for _, dir := range dirs {
		var relOverlay []string
		for file := range e.overlay {
			rel, err := filepath.Rel(dir, file)
			if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
				continue
			}
			// Go's //go:embed never crosses into a nested module.
			crossed := false
			for sub := filepath.Dir(file); sub != dir && sub != filepath.Dir(sub); sub = filepath.Dir(sub) {
				if fileExists(filepath.Join(sub, "go.mod")) {
					crossed = true
					break
				}
			}
			if !crossed {
				relOverlay = append(relOverlay, filepath.ToSlash(rel))
			}
		}
		if len(relOverlay) == 0 {
			continue
		}
		slices.Sort(relOverlay)
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, de := range ents {
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".go") {
				continue
			}
			fp := filepath.Join(dir, de.Name())
			src, err := os.ReadFile(fp)
			if err != nil || !bytes.Contains(src, []byte("//go:embed")) {
				continue
			}
			f, err := parser.ParseFile(fset, fp, src, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil || !importsEmbed(f) {
				continue
			}
			for _, cg := range f.Comments {
				for _, cm := range cg.List {
					rest, ok := strings.CutPrefix(cm.Text, "//go:embed")
					if !ok || (len(rest) > 0 && rest[0] != ' ' && rest[0] != '\t') {
						continue
					}
					for _, pat := range parseEmbedLine(rest) {
						for _, rel := range relOverlay {
							if embedMatches(pat, rel) {
								full := filepath.Join(dir, filepath.FromSlash(rel))
								what := "which gomutator adds for the runs"
								if fileExists(full) {
									what = "which the runs build from gomutator's instrumented copy"
								}
								return fmt.Errorf("%s: the //go:embed pattern %s takes in %s, %s: a process the tests start with other build tags would not find embedded what go test embeds; name the files to embed in the pattern",
									e.rel(fp), pat, e.rel(full), what)
							}
						}
					}
				}
			}
		}
	}
	return nil
}

// importsEmbed reports whether f imports the standard "embed" package.
func importsEmbed(f *ast.File) bool {
	for _, spec := range f.Imports {
		if p, err := strconv.Unquote(spec.Path.Value); err == nil && p == "embed" {
			return true
		}
	}
	return false
}

// parseEmbedLine extracts the whitespace-separated (optionally quoted)
// patterns after "//go:embed" as go/build does.
func parseEmbedLine(s string) []string {
	var out []string
	for len(s) > 0 {
		s = strings.TrimLeft(s, " \t\r")
		if s == "" {
			break
		}
		if s[0] == '"' || s[0] == '`' {
			q := s[0]
			i := 1
			for i < len(s) {
				if s[i] == '\\' && q == '"' && i+1 < len(s) {
					i += 2
					continue
				}
				if s[i] == q {
					i++
					break
				}
				i++
			}
			if u, err := strconv.Unquote(s[:i]); err == nil {
				out = append(out, u)
			}
			s = s[i:]
			continue
		}
		i := strings.IndexAny(s, " \t\r")
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i])
		s = s[i:]
	}
	return out
}

// embedMatches reports whether //go:embed pattern pat matches slash-separated
// path file, respecting the dot/underscore skip rule when "all:" is absent.
func embedMatches(pat, file string) bool {
	all := strings.HasPrefix(pat, "all:")
	glob := path.Clean(strings.TrimPrefix(pat, "all:"))
	if glob == "." {
		if !all {
			for seg := range strings.SplitSeq(file, "/") {
				if strings.HasPrefix(seg, ".") || strings.HasPrefix(seg, "_") {
					return false
				}
			}
		}
		return true
	}
	for p := file; p != "."; p = path.Dir(p) {
		ok, err := path.Match(glob, p)
		if err != nil || !ok {
			continue
		}
		if !all {
			// Without "all:", Go skips files/directories starting with '.' or
			// '_' when walking inside a matched directory.
			if p != file {
				rest := strings.TrimPrefix(file, p+"/")
				for seg := range strings.SplitSeq(rest, "/") {
					if strings.HasPrefix(seg, ".") || strings.HasPrefix(seg, "_") {
						return false
					}
				}
			}
		}
		return true
	}
	return false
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
