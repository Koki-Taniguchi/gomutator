package engine

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// givesSys reports whether package p can give the runtime the system calls
// (Sys) with the initialization order kept, in every build of it — the file
// with the call is in the overlay for the processes the tests start too,
// which build the package with the tags and for the system they like:
//
//   - it depends on syscall in every build (alwaysSys), so the import the
//     file brings is of a package it waits for already; or
//   - it is a command without tests — package main, the last initialized of
//     the only binary that links it (a test binary would link it before
//     others). No test file in another build's files either.
//
// That syscall is among its dependencies in this build is not enough: where
// a file another build leaves out makes the dependency, that build would
// get it from the call alone, and the package would wait for syscall behind
// packages it came before (Codex review 24, 3;
// spec/GomutatorSpec/InitOrder.lean, sure_reach).
func (e *engine) givesSys(p *listPkg) bool {
	if e.alwaysSys(p.ImportPath) {
		return true
	}
	return p.Name == "main" && len(p.TestGoFiles) == 0 && len(p.XTestGoFiles) == 0 &&
		!slices.ContainsFunc(p.IgnoredGoFiles, func(n string) bool { return strings.HasSuffix(n, "_test.go") })
}

// alwaysSys reports whether the package of import path ip (a row of
// e.listed) depends on package syscall in every build: by a chain of
// imports from it to syscall, each made by a file of the importing package
// that every build of that package has. Such a file is a Go file of this
// build that is no test file, does not import "C" (go list has those
// apart, and a build without cgo leaves them out) and has no build
// constraint, in its header or in its name (fileConstraint). Only the
// packages that depend on syscall in this build are looked at.
func (e *engine) alwaysSys(ip string) bool {
	if ip == "syscall" {
		return true
	}
	if v, ok := e.sysChain[ip]; ok {
		return v
	}
	p := e.listed[ip]
	if p == nil {
		return false
	}
	found := slices.Contains(p.Deps, "syscall") && e.chained(p)
	if e.sysChain == nil {
		e.sysChain = map[string]bool{}
	}
	e.sysChain[ip] = found
	return found
}

// chained reports whether a file of p that every build has imports a
// package that depends on syscall in every build (alwaysSys). Only imports of
// syscall, standard-library packages, or packages in the same module as p are
// followed: a child running with -modfile can redirect an external module's
// import path to a different directory without syscall (Codex review 25, 5).
func (e *engine) chained(p *listPkg) bool {
	fset := token.NewFileSet()
	for _, n := range p.GoFiles {
		src, err := os.ReadFile(filepath.Join(p.Dir, n))
		if err != nil {
			continue
		}
		if x, err := fileConstraint(n, src); err != nil || x != nil {
			continue
		}
		f, err := parser.ParseFile(fset, n, src, parser.ImportsOnly)
		if err != nil {
			continue
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			if m, ok := p.ImportMap[path]; ok { // a vendored package
				path = m
			}
			if path != "syscall" {
				q := e.listed[path]
				if q == nil {
					continue
				}
				sameMod := p.Module != nil && q.Module != nil && q.Module.Path == p.Module.Path
				if !q.Standard && !sameMod {
					continue
				}
			}
			if e.alwaysSys(path) {
				return true
			}
		}
	}
	return false
}
