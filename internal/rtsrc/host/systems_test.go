package host

import (
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestHostOnEverySystem: the host's files type-check for every system Go
// builds for: what tells of the processes that ended is package syscall's,
// which differs by system (the kids_ files).
func TestHostOnEverySystem(t *testing.T) {
	out, err := exec.Command("go", "tool", "dist", "list").Output()
	if err != nil {
		t.Fatal(err)
	}
	names, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	saved := build.Default
	defer func() { build.Default = saved }()
	seen := map[string]bool{}
	for port := range strings.FieldsSeq(string(out)) {
		goos, goarch, _ := strings.Cut(port, "/")
		if seen[goos] {
			continue
		}
		seen[goos] = true
		cmd := exec.Command("go", "list", "-f", "{{range context.ToolTags}}{{.}} {{end}}", "unsafe")
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch)
		tags, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", port, err)
		}
		build.Default = saved
		build.Default.GOOS, build.Default.GOARCH, build.Default.CgoEnabled, build.Default.ToolTags = goos, goarch, false, strings.Fields(string(tags))
		fset := token.NewFileSet()
		var files []*ast.File
		for _, de := range names {
			if !strings.HasSuffix(de.Name(), ".go") || strings.HasSuffix(de.Name(), "_test.go") {
				continue
			}
			if ok, err := build.Default.MatchFile(".", de.Name()); err != nil {
				t.Fatal(err)
			} else if !ok {
				continue
			}
			f, err := parser.ParseFile(fset, de.Name(), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		// The runtime from its file, the standard library from its source
		// for the system.
		std := importer.ForCompiler(fset, "source", nil)
		rtFile, err := parser.ParseFile(fset, "../rt.go", nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		const rtPath = "github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
		rtPkg, err := (&types.Config{Importer: std}).Check(rtPath, fset, []*ast.File{rtFile}, nil)
		if err != nil {
			t.Fatalf("%s: the runtime: %v", port, err)
		}
		conf := types.Config{Importer: importerFunc(func(path string) (*types.Package, error) {
			if path == rtPath {
				return rtPkg, nil
			}
			return std.Import(path)
		})}
		if _, err := conf.Check("host", fset, files, nil); err != nil {
			t.Errorf("%s (%d files): %v", port, len(files), err)
		}
		if len(files) != 2 && len(files) != 3 { // host.go and the files of the system: one where none tells of the processes, two on Unix
			t.Errorf("%s: %d files", port, len(files))
		}
	}
	if len(seen) < 15 {
		t.Errorf("%d systems: %v", len(seen), seen)
	}
}

type importerFunc func(string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }
