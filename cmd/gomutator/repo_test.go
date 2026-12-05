package main

import (
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// The tests of this file hold what the repository's documents list by hand
// to the code that decides it, and its files to each other.

// repoFile reads a file of the repository by its path from the root.
func repoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// repoFiles returns the files of the repository under dirs (from the root)
// that match, by their paths from the root: not those of testdata, nor of a
// directory whose name starts with a dot (a cache, Lean's build, Git's).
func repoFiles(t *testing.T, match func(rel string) bool, dirs ...string) []string {
	t.Helper()
	var out []string
	for _, dir := range dirs {
		root := filepath.Join("..", "..")
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if n := d.Name(); n == "testdata" || strings.HasPrefix(n, ".") && n != "." && n != ".." {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if rel = filepath.ToSlash(rel); match(rel) {
				out = append(out, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(out)
	return out
}

func isGo(rel string) bool { return strings.HasSuffix(rel, ".go") }

// section returns the part of a Markdown text under the heading (a line),
// up to the next heading of its level or above.
func section(t *testing.T, text, heading string) string {
	t.Helper()
	_, rest, ok := strings.Cut("\n"+text, "\n"+heading+"\n")
	if !ok {
		t.Fatalf("no heading %q", heading)
	}
	level := strings.Repeat("#", strings.IndexByte(heading, ' '))
	for i, line := range strings.SplitAfter(rest, "\n") {
		if h, _, ok := strings.Cut(line, " "); ok && strings.Trim(h, "#") == "" && h != "" && len(h) <= len(level) {
			return strings.Join(strings.SplitAfter(rest, "\n")[:i], "")
		}
	}
	return rest
}

func sorted(names []string) []string {
	out := slices.Clone(names)
	sort.Strings(out)
	return out
}

// TestReadmeFlags: the README's table of flags has the flags the command
// takes, each once.
func TestReadmeFlags(t *testing.T) {
	var usage strings.Builder
	parseArgs([]string{"-h"}, &usage)
	var want []string
	for _, m := range regexp.MustCompile(`(?m)^  -([\w-]+)`).FindAllStringSubmatch(usage.String(), -1) {
		want = append(want, m[1])
	}
	var got []string
	for _, m := range regexp.MustCompile("(?m)^\\| `--?([a-zA-Z][\\w-]*)").FindAllStringSubmatch(section(t, repoFile(t, "README.md"), "## Usage"), -1) {
		got = append(got, m[1])
	}
	if len(want) == 0 || !slices.Equal(sorted(got), sorted(want)) {
		t.Errorf("the README's flags\n%v\nthe command's\n%v", sorted(got), sorted(want))
	}
}

// TestReadmeReporters: the reports the README's table names for --reporter
// are the ones the command takes.
func TestReadmeReporters(t *testing.T) {
	m := regexp.MustCompile("(?m)^\\| `--reporter ([^`]+)`").FindStringSubmatch(repoFile(t, "README.md"))
	if m == nil {
		t.Fatal("no --reporter in the README's table")
	}
	if got := strings.Split(m[1], `\|`); !slices.Equal(sorted(got), sorted(reporterNames)) {
		t.Errorf("the README's reporters %v, the command's %v", got, reporterNames)
	}
}

// TestReadmeMutators: the README's table of mutators names the mutators
// there are.
func TestReadmeMutators(t *testing.T) {
	var got []string
	for _, m := range regexp.MustCompile(`(?m)^\| ([A-Z]\w+(?:, [A-Z]\w+)*) \|`).FindAllStringSubmatch(section(t, repoFile(t, "README.md"), "## Mutators"), -1) {
		got = append(got, strings.Split(m[1], ", ")...)
	}
	if !slices.Equal(sorted(got), sorted(instrument.Mutators)) {
		t.Errorf("the README's mutators\n%v\ninstrument.Mutators\n%v", sorted(got), sorted(instrument.Mutators))
	}
}

// TestReadmeExitCodes: the exit codes the README gives are the command's.
func TestReadmeExitCodes(t *testing.T) {
	readme := repoFile(t, "README.md")
	_, rest, ok := strings.Cut(readme, "\nExit codes: ")
	if !ok {
		t.Fatal("no exit codes in the README")
	}
	para, _, _ := strings.Cut(rest, "\n\n")
	var got []string
	for _, m := range regexp.MustCompile("`(\\d+)`").FindAllStringSubmatch(para, -1) {
		got = append(got, m[1])
	}
	want := []string{strconv.Itoa(exitOK), strconv.Itoa(exitError), strconv.Itoa(exitGate), strconv.Itoa(exitBaseline)}
	if !slices.Equal(got, want) {
		t.Errorf("the README's exit codes %v, the command's %v", got, want)
	}
}

// TestReadmeLists: lists the README copies from the code and the module:
// the packages the host imports, the systems with a lock on the cache, the
// Go version, no dependency.
func TestReadmeLists(t *testing.T) {
	readme := strings.Join(strings.Fields(repoFile(t, "README.md")), " ")
	names := func(before, after string) []string {
		_, rest, ok := strings.Cut(readme, before)
		list, _, ok2 := strings.Cut(rest, after)
		if !ok || !ok2 {
			t.Fatalf("no %q ... %q in the README", before, after)
		}
		return regexp.MustCompile(`[\w/]+`).FindAllString(strings.ReplaceAll(list, " and ", " "), -1)
	}
	if got := names("runtime's part for the tests imports (", ":"); !slices.Equal(got, rtsrc.HostImports) {
		t.Errorf("the host's imports in the README\n%v\nrtsrc.HostImports\n%v", got, rtsrc.HostImports)
	}
	flock, _, _ := strings.Cut(repoFile(t, "internal/engine/lock_flock.go"), "\n")
	if got, want := names("another on it stops at once; on ", ","+" elsewhere"), strings.Split(strings.TrimPrefix(flock, "//go:build "), " || "); !slices.Equal(got, want) {
		t.Errorf("the systems with a lock in the README %v, of lock_flock.go %v", got, want)
	}
	mod := repoFile(t, "go.mod")
	m := regexp.MustCompile(`(?m)^go (\S+)$`).FindStringSubmatch(mod)
	if m == nil || !strings.Contains(readme, "Requires Go "+m[1]+" or later") {
		t.Errorf("the README does not require the Go of go.mod (%v)", m)
	}
	if strings.Contains(mod, "require") != !strings.Contains(readme, "Only the standard library.") {
		t.Errorf("go.mod requires modules, or the README no longer says it does not")
	}
}

// TestNoCgo: no file of gomutator imports "C".
func TestNoCgo(t *testing.T) {
	fset := token.NewFileSet()
	for _, rel := range repoFiles(t, isGo, "cmd", "internal") {
		f, err := parser.ParseFile(fset, rel, repoFile(t, rel), parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range f.Imports {
			if im.Path.Value == `"C"` {
				t.Errorf("%s imports C", rel)
			}
		}
	}
}

// TestNoticeNamesAdaptedFiles: the files that say they hold code adapted
// from Go's source are the ones NOTICE lists.
func TestNoticeNamesAdaptedFiles(t *testing.T) {
	var said []string
	for _, rel := range repoFiles(t, isGo, "cmd", "internal") {
		if strings.HasSuffix(rel, "_test.go") {
			continue
		}
		if strings.Contains(strings.Join(strings.Fields(repoFile(t, rel)), " "), "adapted from the Go source") {
			said = append(said, rel)
		}
	}
	var listed []string
	for _, m := range regexp.MustCompile(`(?m)^- (\S+\.go):`).FindAllStringSubmatch(repoFile(t, "NOTICE"), -1) {
		listed = append(listed, m[1])
	}
	if !slices.Equal(said, sorted(listed)) {
		t.Errorf("files that say so %v, NOTICE lists %v", said, sorted(listed))
	}
}

var (
	wordRE = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_']*`)
	// A name in backticks: an identifier, qualified or not, a call of one.
	nameRE = regexp.MustCompile("`([A-Za-z_][A-Za-z0-9_']*(?:\\.[A-Za-z_][A-Za-z0-9_']*)*)(?:\\(\\))?`")
	// A function literal as a stack names it (F.func1): no declaration.
	literalRE = regexp.MustCompile(`^func\d+$`)
)

// TestNamesResolve: a name in backticks in a document, or in a comment of
// the Lean model, is a word of the Go sources or of the model's code: one
// that was renamed or removed is found here. So are a theorem a Go comment
// cites by its file, and the file a document links.
func TestNamesResolve(t *testing.T) {
	words := map[string]bool{}
	for _, rel := range repoFiles(t, isGo, "cmd", "internal") {
		for _, w := range wordRE.FindAllString(repoFile(t, rel), -1) {
			words[w] = true
		}
	}
	lean := repoFiles(t, func(rel string) bool { return strings.HasSuffix(rel, ".lean") }, "spec")
	comment := regexp.MustCompile(`(?s)/-.*?-/|--[^\n]*`)
	theorems := map[string]map[string]bool{} // by the file's name
	for _, rel := range lean {
		src := repoFile(t, rel)
		for _, w := range wordRE.FindAllString(comment.ReplaceAllString(src, ""), -1) {
			words[w] = true
		}
		ths := map[string]bool{}
		for _, m := range regexp.MustCompile(`(?m)^(?:private )?theorem (\S+)`).FindAllStringSubmatch(src, -1) {
			ths[m[1]] = true
		}
		theorems[filepath.Base(rel)] = ths
	}
	check := func(rel, text string) {
		for i, line := range strings.Split(text, "\n") {
			for _, m := range nameRE.FindAllStringSubmatch(line, -1) {
				last := m[1][strings.LastIndexByte(m[1], '.')+1:]
				if m[1] == "unsafe."+last && types.Unsafe.Scope().Lookup(last) != nil {
					continue // of Go's, which the sources need not name
				}
				if !words[last] && !literalRE.MatchString(last) {
					t.Errorf("%s:%d: `%s` is no name of the Go sources or of the Lean model", rel, i+1, m[1])
				}
			}
		}
	}
	docs := repoFiles(t, func(rel string) bool { return strings.HasSuffix(rel, ".md") }, ".")
	link := regexp.MustCompile(`\]\(([^)#\s]+)(?:#[^)]*)?\)`)
	for _, rel := range docs {
		text := repoFile(t, rel)
		check(rel, text)
		for _, m := range link.FindAllStringSubmatch(text, -1) {
			if strings.Contains(m[1], "://") {
				continue
			}
			if _, err := os.Stat(filepath.Join("..", "..", filepath.Dir(rel), filepath.FromSlash(m[1]))); err != nil {
				t.Errorf("%s links %s: %v", rel, m[1], err)
			}
		}
	}
	for _, rel := range lean {
		for _, c := range comment.FindAllString(repoFile(t, rel), -1) {
			if strings.Contains(c, "binPkg_test") {
				c = strings.ReplaceAll(c, "`binPkg_test`", "") // the test package of binPkg, as it is called there
			}
			check(rel, c)
		}
	}
	// A row of the model's table is a file and the theorems it proves (a
	// definition, where the row is about one); each file with a theorem
	// has one.
	var rows [][]string
	table := slices.Contains(docs, "spec/README.md")
	if table {
		rows = regexp.MustCompile("(?m)^\\| `(\\w+)` \\| ([^|]*) \\|").FindAllStringSubmatch(repoFile(t, "spec/README.md"), -1)
	}
	inTable := map[string]bool{}
	for _, m := range rows {
		inTable[m[1]+".lean"] = true
	}
	for name, ths := range theorems {
		if table && len(ths) > 0 && !inTable[name] {
			t.Errorf("spec/README.md has no row for %s", name)
		}
	}
	for _, m := range rows {
		src := repoFile(t, "spec/GomutatorSpec/"+m[1]+".lean")
		for _, n := range nameRE.FindAllStringSubmatch(m[2], -1) {
			if !regexp.MustCompile(`(?m)^(?:private )?(?:theorem|def) (?:\w+\.)*` + regexp.QuoteMeta(n[1]) + `\s`).MatchString(src) {
				t.Errorf("spec/README.md: %s.lean has no theorem %s", m[1], n[1])
			}
		}
	}
	// A citation is a file of the model, a comma or a colon, and theorems
	// up to a closing parenthesis: the names with an underscore among them.
	cite := regexp.MustCompile(`(\w+\.lean)[,:]([^)]*)\)`)
	for _, rel := range repoFiles(t, isGo, "cmd", "internal") {
		text := regexp.MustCompile(`\n\s*// ?`).ReplaceAllString(repoFile(t, rel), " ")
		for _, m := range cite.FindAllStringSubmatch(text, -1) {
			ths, ok := theorems[m[1]]
			if !ok {
				t.Errorf("%s cites %s: no such file of the model", rel, m[1])
				continue
			}
			for _, name := range wordRE.FindAllString(m[2], -1) {
				if strings.Contains(name, "_") && !ths[name] {
					t.Errorf("%s cites %s of %s: no such theorem", rel, name, m[1])
				}
			}
		}
	}
	if len(theorems) == 0 || !slices.Contains(docs, "README.md") {
		t.Errorf("%d files of the model, documents %v", len(theorems), docs)
	}
}
