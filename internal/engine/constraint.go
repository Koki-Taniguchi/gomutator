package engine

import (
	"bytes"
	"errors"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

// Parts of this file are adapted from the Go source (go/build,
// internal/syslist): Copyright 2009 The Go Authors, under the BSD-style
// license in the NOTICE file.

// knownOS and knownArch are the systems and the architectures the go
// command reads at the end of a file's name, to build the file for them
// only (internal/syslist's KnownOS and KnownArch; TestKnownSystems holds
// them against the toolchain's source).
var knownOS = set("aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js", "linux", "nacl", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos")

var knownArch = set("386", "amd64", "amd64p32", "arm", "armbe", "arm64", "arm64be", "loong64", "mips", "mipsle", "mips64", "mips64le", "mips64p32", "mips64p32le",
	"ppc", "ppc64", "ppc64le", "riscv", "riscv64", "s390", "s390x", "sparc", "sparc64", "wasm")

func set(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

// fileHeader reads the header of a Go file as the go command does
// (go/build's parseFileHeader, which this follows line by line): plus is
// the leading run of blank lines and // comments up to the last blank line
// before the first line that is neither, where alone a // +build line
// counts (a comment right above the package clause, with no blank line
// between, is the package's documentation, not a constraint); goBuild is
// the //go:build line, anywhere before the first text that is no comment
// and outside a /* */ comment. Two such lines are an error.
func fileHeader(content []byte) (plus []byte, goBuild string, err error) {
	// Match go/build/read.go: strip a single UTF-8 BOM at offset 0 so a
	// leading //go:build or // +build line is recognized as a comment.
	content = bytes.TrimPrefix(content, []byte{0xEF, 0xBB, 0xBF})
	end := 0
	p := content
	ended := false       // a line that is neither blank nor a // comment was seen
	inSlashStar := false // in a /* */ comment
Lines:
	for len(p) > 0 {
		line := p
		if i := bytes.IndexByte(line, '\n'); i >= 0 {
			line, p = line[:i], p[i+1:]
		} else {
			p = p[len(p):]
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 && !ended {
			end = len(content) - len(p)
			continue Lines
		}
		if !bytes.HasPrefix(line, []byte("//")) {
			ended = true
		}
		if !inSlashStar && isGoBuildComment(line) {
			if goBuild != "" {
				return nil, "", errors.New("multiple //go:build comments")
			}
			goBuild = string(line)
		}
	Comments:
		for len(line) > 0 {
			if inSlashStar {
				if i := bytes.Index(line, []byte("*/")); i >= 0 {
					inSlashStar = false
					line = bytes.TrimSpace(line[i+2:])
					continue Comments
				}
				continue Lines
			}
			if bytes.HasPrefix(line, []byte("//")) {
				continue Lines
			}
			if bytes.HasPrefix(line, []byte("/*")) {
				inSlashStar = true
				line = bytes.TrimSpace(line[2:])
				continue Comments
			}
			break Lines // text that is no comment
		}
	}
	return content[:end], goBuild, nil
}

// isGoBuildComment is go/build's: //go:build alone, or followed by a space.
func isGoBuildComment(line []byte) bool {
	rest, ok := bytes.CutPrefix(line, []byte("//go:build"))
	return ok && (len(rest) == 0 || len(bytes.TrimSpace(rest)) < len(rest))
}

// fileConstraint returns the build constraint of the Go file named name
// with the content src: its //go:build line, or its // +build lines without
// one (fileHeader; go/build's shouldBuild), and the system and architecture
// its name ends with (go/build's goodOSArchFile, which reads them as tags);
// nil for a file every build has. An error is one the go command refuses
// the file for.
func fileConstraint(name string, src []byte) (constraint.Expr, error) {
	var x constraint.Expr
	and := func(a, b constraint.Expr) constraint.Expr {
		if a == nil {
			return b
		}
		return &constraint.AndExpr{X: a, Y: b}
	}
	plus, goBuild, err := fileHeader(src)
	if err != nil {
		return nil, err
	}
	if goBuild != "" {
		if x, err = constraint.Parse(goBuild); err != nil {
			return nil, err
		}
	} else {
		for line := range bytes.Lines(plus) {
			text := string(bytes.TrimSpace(line))
			if !strings.HasPrefix(text, "//") || !constraint.IsPlusBuild(text) {
				continue
			}
			if e, err := constraint.Parse(text); err == nil { // one that does not parse is no constraint
				x = and(x, e)
			}
		}
	}
	name, _, _ = strings.Cut(name, ".")
	if i := strings.Index(name, "_"); i >= 0 {
		l := strings.Split(name[i:], "_")
		if n := len(l); l[n-1] == "test" {
			l = l[:n-1]
		}
		if n := len(l); n >= 2 && knownOS[l[n-2]] && knownArch[l[n-1]] {
			x = and(and(x, &constraint.TagExpr{Tag: l[n-2]}), &constraint.TagExpr{Tag: l[n-1]})
		} else if n >= 1 && (knownOS[l[n-1]] || knownArch[l[n-1]]) {
			x = and(x, &constraint.TagExpr{Tag: l[n-1]})
		}
	}
	return x, nil
}

// otherTestMains returns the build constraint of a TestMain gomutator adds
// to the tests of package p, which has none in this build: not the builds
// of the files of its directory that this one leaves out and that name
// TestMain (namesTestMain). A test binary has one TestMain, and a go test
// the tests start with other tags, or for another system, builds the
// directory with the overlay's files: the TestMain of a file it has then
// is the one. nil where no such file is.
func otherTestMains(p *listPkg) constraint.Expr {
	var x constraint.Expr
	fset := token.NewFileSet()
	for _, n := range p.IgnoredGoFiles {
		src, err := os.ReadFile(filepath.Join(p.Dir, n))
		if err != nil {
			continue
		}
		f, err := parser.ParseFile(fset, n, src, parser.SkipObjectResolution)
		if err != nil || !namesTestMain(f) {
			continue // a file that does not parse is in no build that goes on
		}
		c, err := fileConstraint(n, src)
		if err != nil || c == nil {
			continue
		}
		var not constraint.Expr = &constraint.NotExpr{X: c}
		if x != nil {
			not = &constraint.AndExpr{X: x, Y: not}
		}
		x = not
	}
	return x
}
