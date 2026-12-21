package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type listModule struct {
	Path      string
	Version   string
	Replace   *listModule
	Dir       string
	GoVersion string
	Main      bool
}

type listPkg struct {
	ImportPath      string
	Name            string
	Dir             string
	GoFiles         []string
	CgoFiles        []string
	TestGoFiles     []string
	XTestGoFiles    []string
	IgnoredGoFiles  []string // left out by their build constraints (otherTestMains)
	EmbedFiles      []string
	TestEmbedFiles  []string
	XTestEmbedFiles []string
	// The patterns of the three, asked for under the overlay (ownEmbedded).
	EmbedPatterns      []string
	TestEmbedPatterns  []string
	XTestEmbedPatterns []string
	// What else the build compiles or links (otherFiles).
	CFiles       []string
	CXXFiles     []string
	MFiles       []string
	FFiles       []string
	SFiles       []string
	HFiles       []string
	SwigFiles    []string
	SwigCXXFiles []string
	SysoFiles    []string
	Imports      []string
	ImportMap    map[string]string
	Deps         []string
	Export       string
	Standard     bool
	DepOnly      bool
	ForTest      string
	Module       *listModule
	Error        *struct{ Err string }
}

// otherFiles returns the files of the package that are not Go files but
// that the build compiles or links: C, C++, Objective-C, Fortran, assembly,
// headers, SWIG and .syso files (otherFields).
func (p *listPkg) otherFiles() []string {
	return slices.Concat(p.CFiles, p.CXXFiles, p.MFiles, p.FFiles, p.SFiles, p.HFiles, p.SwigFiles, p.SwigCXXFiles, p.SysoFiles)
}

// otherFields are the go list fields of otherFiles.
const otherFields = "CFiles,CXXFiles,MFiles,FFiles,SFiles,HFiles,SwigFiles,SwigCXXFiles,SysoFiles"

func (p *listPkg) main() bool {
	return p.Module != nil && p.Module.Main && p.ForTest == "" && !strings.Contains(p.ImportPath, " [") && !p.testMain()
}

// testMain reports whether p is the main package go test generates for a
// test binary, and not a package of the same import path: go list -test
// names it "<package>.test", which a directory can be named too (a.test
// beside a, the library example.org/rules.test, the root of the module
// sample.test). The generated one holds one file, the _testmain.go go list
// wrote into the build cache, by its absolute path (cmd/go/internal/list);
// the files of a package are names in its directory.
func (p *listPkg) testMain() bool {
	return strings.HasSuffix(p.ImportPath, ".test") && len(p.GoFiles) == 1 && filepath.IsAbs(p.GoFiles[0])
}

// execGo runs the go command in the module root: the engine's goRun.
func (e *engine) execGo(ctx context.Context, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = e.root
	cmd.Env = withPWD(e.env, e.root)
	// go test -c needs JSON build events even if the caller prefers
	// build errors on stderr. Keep the tests' own environment intact.
	if len(args) > 0 && args[0] == "test" && slices.Contains(args, "-c") {
		for i, kv := range cmd.Env {
			name, value, _ := strings.Cut(kv, "=")
			if envNameEqual(name, "GODEBUG", runtime.GOOS == "windows") && strings.Contains(value, "gotestjsonbuildtext=1") {
				cmd.Env[i] += ",gotestjsonbuildtext=0"
			}
		}
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.Bytes(), errOut.Bytes(), err
}

// withPWD sets PWD to dir, as os/exec does only when a command's Env is nil.
// The go command takes its working directory from PWD when it names the
// directory it runs in; an inherited PWD that names another makes it resolve
// the symbolic links on the way (/var to /private/var on macOS), and report
// paths that are not under the module root found before.
func withPWD(env []string, dir string) []string {
	return append(slices.Clip(env), "PWD="+dir)
}

func (e *engine) goList(ctx context.Context, args ...string) ([]*listPkg, error) {
	out, stderr, err := e.goRun(ctx, append([]string{"list", "-e"}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("go list: %v\n%s", err, stderr)
	}
	var pkgs []*listPkg
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listPkg
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list output: %v", err)
		}
		pkgs = append(pkgs, &p)
	}
	return pkgs, nil
}

func (e *engine) goOutput(ctx context.Context, args ...string) (string, error) {
	out, stderr, err := e.goRun(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, stderr)
	}
	return strings.TrimSpace(string(out)), nil
}
