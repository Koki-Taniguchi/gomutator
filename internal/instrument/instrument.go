// Package instrument compiles every mutant of a Go source file into the file
// at once (mutation switching). The output is plain Go: each mutated
// expression becomes a function literal that asks the runtime which variant
// is active, and statement mutants become switches. Line numbers are kept:
// nothing the instrumenter adds contains a newline, except the
// uninstrumented copies of the functions after the last line (twin.go).
package instrument

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strconv"
	"strings"
)

// Options configure the instrumentation.
type Options struct {
	// RTImport is the import path of the runtime package.
	RTImport string
	// Module is the path of the module: the uses of the constants its
	// packages declare are mutated (NamedConstant).
	Module string
	// AridCallees are extra callee patterns treated as logging, in addition to
	// the built-in ones: "pkg/path.Func", "pkg/path.Type.Method", "pkg/path.*",
	// "pkg/path.Type.*".
	AridCallees []string
	// Disabled holds mutant keys that failed to compile; their sites are left out.
	Disabled map[string]bool
	// ExcludeMutators holds mutator names to skip.
	ExcludeMutators map[string]bool
	// ProbesOnly adds the function entry probes and no mutant.
	ProbesOnly bool
	// Sys has the package give the runtime the system calls, with package
	// syscall's functions: for a package that imports syscall already,
	// directly or not (see Instrument).
	Sys bool
	// MutateNoise mutates what is left out as noise: logging but for the
	// AridCallees (log, log/slog, print, fmt.Fprint* to os.Stderr), error and
	// panic messages and usage texts, literals beside an error that is not
	// nil.
	MutateNoise bool
}

// Package is a type-checked package to instrument.
type Package struct {
	Fset  *token.FileSet
	Types *types.Package
	Info  *types.Info
	Files []*SourceFile
	// Hidden are the names of the universe that mean another thing where
	// the package is built with its test files, which declare them (a test
	// file's own len): the functions and variables whose code uses one are
	// not mutated. What is known of their code (that len has no effect,
	// that panic ends the function) holds for Go's. No mutant has one its
	// declaration lacks either (max for min, with max among them).
	Hidden map[string]bool
	// Differs are the function declarations and the specifications of
	// variables that mean another thing where the package is built with
	// its test files (Differs: a method a test file declares in place of
	// an embedded field's): not mutated either.
	Differs map[ast.Node]bool
	// Taken are identifiers of the files a build can add to the package's
	// block (its test files, the files another system or tag has): no
	// name the instrumentation makes up starts as one of them does
	// (Prefix).
	Taken []string

	sets typeSets // the type sets of its constraints, made by newCollector
}

// UsesHidden reports whether the code of n uses a name of the universe that
// the package's test files declare for it (Hidden), as Go declares it.
func (p *Package) UsesHidden(n ast.Node) bool {
	if len(p.Hidden) == 0 {
		return false
	}
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && p.Hidden[id.Name] {
			if obj := p.Info.Uses[id]; obj != nil && obj.Parent() == types.Universe {
				found = true
			}
		}
		return !found
	})
	return found
}

// SourceFile is one non-test source file of a package.
type SourceFile struct {
	Rel string // path relative to the module root, slash separated
	Src []byte
	AST *ast.File
}

// Mutant describes one mutant.
type Mutant struct {
	Key         string `json:"key"`
	File        string `json:"file"`
	Local       int    `json:"local"`
	Scope       string `json:"scope"`
	Func        string `json:"func"`
	Mutator     string `json:"mutator"`
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
	Line        int    `json:"line"`
	Col         int    `json:"col"`
	EndLine     int    `json:"endLine"`
	EndCol      int    `json:"endCol"`
	Weak        bool   `json:"weak,omitempty"`
	// Role tells apart mutants whose replacements show alike: "left
	// operand" and "right operand", what the left or the right operand
	// alone of at() && at() keeps. The replacement is the code either runs.
	Role string `json:"role,omitempty"`
	// Replacement, where it is code, is what, written over the source from
	// Line:Col to EndLine:EndCol, is the mutant: its tokens, its line
	// breaks. Display is the replacement as a report shows it where that is
	// other: white space collapsed, the operand alone (at() for at() &&
	// true over two lines), cut at 120 bytes.
	Display string `json:"display,omitempty"`
	// CompileError is set for mutants left out because their site did not compile.
	CompileError bool `json:"compileError,omitempty"`
}

// Shown returns the replacement as a report shows it (Display, or the
// Replacement): after the role, if any ("left operand: at()"), where a
// report that cuts it tells the two apart.
func (m Mutant) Shown() string {
	shown := m.Display
	if shown == "" {
		shown = m.Replacement
	}
	if m.Role == "" {
		return shown
	}
	return m.Role + ": " + shown
}

// Scope is a function (or a package-level variable) whose hash keys the cache.
type Scope struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Hash    string `json:"hash"`
	Probe   int    `json:"probe"` // index of the entry probe, -1 when none
	Line    int    `json:"line"`
	EndLine int    `json:"endLine"`
	// Local is set for a package-level variable whose value only the
	// package's own code can read (see readers.go). Readers then lists the
	// functions that read it and Vars the variables whose values derive
	// from it, itself included.
	Local   bool     `json:"local,omitempty"`
	Readers []string `json:"readers,omitempty"`
	Vars    []string `json:"vars,omitempty"`
}

// FileResult is the instrumentation of one file.
type FileResult struct {
	Rel      string
	Out      []byte
	Mutants  []Mutant
	Scopes   []Scope
	DeclHash string // hash of the file's non-function declarations
	Tag      string

	shift  int
	ranges []outRange
	decl   string // the declaration of the file's variable
}

// outRange is where a site's instrumented text is in Out (before the shift),
// with the keys of its mutants.
type outRange struct {
	start, end int
	keys       []string
}

// SitesAt returns the keys of the mutants of the innermost site whose
// instrumented text covers line:col (1-based, bytes) of Out.
func (r *FileResult) SitesAt(line, col int) []string {
	off := offsetOf(r.Out, line, col)
	if off < 0 {
		return nil
	}
	var best *outRange
	for i := range r.ranges {
		rg := &r.ranges[i]
		if rg.start+r.shift <= off && off < rg.end+r.shift {
			if best == nil || rg.end-rg.start < best.end-best.start {
				best = rg
			}
		}
	}
	if best == nil {
		return nil
	}
	return best.keys
}

func offsetOf(b []byte, line, col int) int {
	l := 1
	for i := 0; i <= len(b); i++ {
		if l == line {
			if i+col-1 <= len(b) {
				return i + col - 1
			}
			return -1
		}
		if i < len(b) && b[i] == '\n' {
			l++
		}
	}
	return -1
}

// Instrument instruments every file of pkg, in the order the compiler gets
// them.
//
// The instrumentation leaves the order in which Go initializes the
// package's variables, and the packages, as it is without it:
//
//   - The variables of the files (the runtime's File) need no code to
//     initialize, and are all declared in a file of their own, the second
//     result, which the caller names so that it is the package's first:
//     before every other declaration of the package. Go initializes the
//     variable that is ready and declared first, and a variable whose
//     initialization calls a function waits for the ones the function
//     uses: declared after it, or in a later file, a file's variable would
//     let a variable that does not wait for it go first.
//   - The runtime has nothing to initialize, nor do its imports: importing
//     it adds nothing to wait for (see package rtsrc).
//   - With opts.Sys, a variable declared before the package's own is the
//     call that gives the runtime the system calls, through an import of
//     syscall, in a file of its own (the third result, which the caller
//     names so that it follows the second): the package imports syscall
//     already, and waits for nothing more.
func Instrument(pkg *Package, opts *Options) (files []*FileResult, decls, sys []byte) {
	cs := make([]*collector, len(pkg.Files))
	for i, f := range pkg.Files {
		cs[i] = newCollector(pkg, f, opts)
		cs[i].collect()
	}
	setReaders(pkg, cs)
	framed := framesSeen(pkg)
	for _, c := range cs {
		c.framed = framed
		// A run that ran a function depends on whether a reader of the
		// stack saw its copy or itself, which code elsewhere decides (the
		// package's tests too): its scope's hash says which.
		for i, d := range c.decls {
			if fd, ok := d.(*ast.FuncDecl); ok && framed[pkg.Info.Defs[fd.Name]] {
				c.scopes[i].Hash = hashKey(c.scopes[i].Hash, "framed")
			}
		}
	}
	inlineDecl := pkg.Types.Name() == "main"
	var out []*FileResult
	for i, f := range pkg.Files {
		out = append(out, instrumentFile(f, opts, cs[i], inlineDecl))
	}
	if len(out) == 0 {
		return nil, nil, nil
	}
	// The files' variables, in a file of their own: the engine names it so
	// that it is the package's first in every build (one for another system
	// leaves out some of the package's files, never this one), and its
	// variables, which wait for nothing, are declared before all the others.
	// For package main, each file declares only a helper function calling
	// rt.FileFor (and rt.Sys when opts.Sys) with no package-level variables at
	// all, so single-file builds (`go run main.go`) compile and record dry-run
	// coverage without a sibling decls/sys file and without altering package
	// variable InitOrder (Codex review 26, 1; review 27, 1 & 2).
	// The call that gives the runtime the system calls is in a second one,
	// which a build for Plan 9 leaves out.
	rt := cs[0].pfx + "rt" // no name of the package: its first file imports the runtime by it
	if !inlineDecl {
		var d strings.Builder
		d.WriteString("package " + pkg.Types.Name() + "\n\nimport " + rt + " " + strconv.Quote(opts.RTImport) + "\n\n")
		for i, r := range out {
			d.WriteString("var " + cs[i].pfx + "F_" + cs[i].tag + " = " + rt + "." + r.decl + "\n")
		}
		decls = []byte(d.String())
	}
	if opts.Sys {
		sys = sysFile(pkg.Types.Name(), rt, cs[0].pfx+"sys", opts.RTImport)
	}
	return out, decls, sys
}

// sysCall is the call that gives the runtime the system calls, with the
// runtime imported as rt and package syscall as sys: the same text on every
// system that has them so (not Plan 9: sysConstraint). It names nothing but
// what the two packages export: a name of the universe (len, bool, nil)
// would be the package's own if it declares one, in its test files too,
// and the call would run the package's code.
func sysCall(rt, sys string) string {
	return rt + ".Sys(" + sys + ".Getpid, " + sys + ".Getppid, " + sys + ".Exit, " + sys + ".Unlink, " + sys + ".Open, " + sys + ".Write, " + sys + ".Close, " +
		sys + ".O_WRONLY|" + sys + ".O_CREAT|" + sys + ".O_APPEND|" + sys + ".O_CLOEXEC, " + sys + ".O_TRUNC, " + sys + ".O_EXCL, " + sys + ".EINTR, " + sys + ".EEXIST)"
}

// MayEmit reports whether the code the instrumentation adds to a package's
// files may use the name of the universe, meaning what Go declares: a type
// (the result of a function literal that stands for an expression), true,
// false and nil, and new (a type's zero value, *new(T)). It adds no other:
// not a function of the universe but new (the call that gives the runtime
// the system calls had len), nor iota. A mutant may: one that is another
// function's call (min for max) is the text a hand would write.
func MayEmit(name string) bool {
	switch types.Universe.Lookup(name).(type) {
	case *types.TypeName, *types.Nil:
		return true
	case *types.Const:
		return name != "iota"
	case *types.Builtin:
		return name == "new"
	}
	return false
}

// sysConstraint leaves the call out of a build for Plan 9, where package
// syscall has other functions: a program built for it under the overlay
// (by a test) compiles, and records nothing.
const sysConstraint = "//go:build !plan9\n\n"

// SysFile is a file for a package main that is not instrumented, with the
// call that gives the runtime the system calls: a command that links only
// instrumented packages without the call could write nothing. Its imports
// have names that start as none of taken does, the identifiers of the
// command's files (Prefix).
func SysFile(rtImport string, taken []string) []byte {
	p := Prefix(taken)
	return sysFile("main", p+"rt", p+"sys", rtImport)
}

func sysFile(pkg, rt, sys, rtImport string) []byte {
	return []byte(sysConstraint + "package " + pkg + "\n\nimport (\n\t" + rt + " " + strconv.Quote(rtImport) + "\n\t" + sys + " \"syscall\"\n)\n\nvar _ = " + sysCall(rt, sys) + "\n")
}

// FileTag is the suffix of the per-file identifiers the instrumenter declares.
func FileTag(rel string) string {
	h := sha256.Sum256([]byte(rel))
	return hex.EncodeToString(h[:4])
}

func hashKey(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func instrumentFile(f *SourceFile, opts *Options, c *collector, inlineDecl bool) *FileResult {
	res := &FileResult{Rel: f.Rel, Tag: c.tag, DeclHash: c.declHash()}
	res.Scopes = c.scopes

	// Drop sites with a disabled mutant, report their mutants as compile errors.
	var live []*site
	for _, s := range c.sites {
		drop := false
		for _, m := range s.mutants {
			if opts.Disabled[m.Key] {
				drop = true
			}
		}
		if drop {
			for _, m := range s.mutants {
				mm := *m
				mm.CompileError = true
				mm.Local = -1
				res.Mutants = append(res.Mutants, mm)
			}
			continue
		}
		live = append(live, s)
	}
	sort.SliceStable(live, func(i, j int) bool {
		a, b := live[i], live[j]
		if a.start != b.start {
			return a.start < b.start
		}
		if a.insert != b.insert {
			return a.insert
		}
		if a.end != b.end {
			return a.end > b.end
		}
		return a.depth < b.depth
	})
	n := 0
	for _, s := range live {
		s.first = n
		for k, m := range s.mutants {
			m.Local = n + k
			res.Mutants = append(res.Mutants, *m)
		}
		n += len(s.mutants)
	}
	twins := c.fastPaths(live)
	sort.SliceStable(res.Mutants, func(i, j int) bool {
		a, b := res.Mutants[i], res.Mutants[j]
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Col != b.Col {
			return a.Col < b.Col
		}
		return a.Key < b.Key
	})

	fileRef := c.pfx + "F_" + c.tag
	if inlineDecl {
		fileRef += "()"
	}
	r := &renderer{c: c, src: f.Src, sites: live, p: c.pfx, file: fileRef, rt: c.pfx + "rt", usedAliases: map[string]bool{}}
	r.emit(0, len(f.Src), -1)
	body := r.buf.Bytes()

	// Imports go on the package clause's line.
	at := c.fileOff(f.AST.Name.End())
	var hdr strings.Builder
	hdr.WriteString("; import (" + c.pfx + "rt \"" + opts.RTImport + "\"")
	if inlineDecl && opts.Sys {
		hdr.WriteString("; " + c.pfx + "sys \"syscall\"")
	}
	for _, p := range c.aliasOrder {
		if r.usedAliases[p] {
			hdr.WriteString("; " + c.aliases[p] + " \"" + p + "\"")
		}
	}
	hdr.WriteString(")")
	var out []byte
	out = append(out, body[:at]...)
	out = append(out, hdr.String()...)
	out = append(out, body[at:]...)
	if out[len(out)-1] != '\n' { // out has the imports at least
		out = append(out, '\n')
	}
	if inlineDecl {
		sysStmt := ""
		if opts.Sys {
			sysStmt = sysCall(r.rt, c.pfx+"sys") + "; "
		}
		out = append(out, "func "+c.pfx+"F_"+c.tag+"() *"+r.rt+".File { "+sysStmt+"return "+r.rt+".FileFor("+strconv.Quote(f.Rel)+", "+itoa(n)+", "+itoa(c.probes)+") }\n"...)
	} else {
		out = append(out, "var _ *"+r.rt+".File\n"...) // the import is used, whatever the file has
	}
	out = append(out, twins...)
	res.Out = out
	res.shift = hdr.Len()
	res.ranges = r.ranges
	res.decl = "File{Key: " + strconv.Quote(f.Rel) + ", Mutants: " + itoa(n) + ", Scopes: " + itoa(c.probes) + "}"
	return res
}
