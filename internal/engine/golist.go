package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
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
	EmbedFiles      []string
	TestEmbedFiles  []string
	XTestEmbedFiles []string
	Imports         []string
	ImportMap       map[string]string
	Deps            []string
	Export          string
	Standard        bool
	DepOnly         bool
	ForTest         string
	Module          *listModule
	Error           *struct{ Err string }
}

func (p *listPkg) main() bool {
	return p.Module != nil && p.Module.Main && p.ForTest == "" && !strings.Contains(p.ImportPath, " [") && !strings.HasSuffix(p.ImportPath, ".test")
}

// execGo runs the go command in the module root: the engine's goRun.
func (e *engine) execGo(ctx context.Context, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = e.root
	cmd.Env = withPWD(e.env, e.root)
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
