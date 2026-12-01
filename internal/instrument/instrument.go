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
	// TestsReadFrames is whether a test file of the package (its own or
	// an external test's) refers to a reader of the stack (ReadsFrames):
	// a test can put one into the package's function values or have it
	// called through the package's interfaces, which the package's files
	// do not show.
	TestsReadFrames bool
	// TestNames are the identifiers the package's test files use
	// (Names): a function of the package a test names, one from which a
	// reader of the stack is reached, may be put into the package's function
	// values, or called from a test's function the package calls through one.
	TestNames map[string]bool
	// Reaching is set by Instrument: the names of the package's functions
	// from which a reader of the stack is reached through its own calls,
	// the ones TestNames count for. They depend on the package's files
	// alone, so that what of TestNames matters is known without
	// instrumenting it again.
	Reaching []string

	sets typeSets // the type sets of its constraints, made by newCollector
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
	// CompileError is set for mutants left out because their site did not compile.
	CompileError bool `json:"compileError,omitempty"`
}

// Shown returns the replacement as a report shows it: after the role, if
// any ("left operand: at()"), where a report that cuts it tells the two
// apart.
func (m Mutant) Shown() string {
	if m.Role == "" {
		return m.Replacement
	}
	return m.Role + ": " + m.Replacement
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

// Instrument instruments every file of pkg.
func Instrument(pkg *Package, opts *Options) []*FileResult {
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
	var out []*FileResult
	for i, f := range pkg.Files {
		out = append(out, instrumentFile(f, opts, cs[i]))
	}
	return out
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

func instrumentFile(f *SourceFile, opts *Options, c *collector) *FileResult {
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

	r := &renderer{c: c, src: f.Src, sites: live, p: c.pfx, file: c.pfx + "F_" + c.tag, rt: c.pfx + "rt", usedAliases: map[string]bool{}}
	r.emit(0, len(f.Src), -1)
	body := r.buf.Bytes()

	// Imports go on the package clause's line, the registration after the last line.
	at := c.fileOff(f.AST.Name.End())
	var hdr strings.Builder
	hdr.WriteString("; import (" + c.pfx + "rt \"" + opts.RTImport + "\"")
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
	out = append(out, "var "+r.file+" = "+r.rt+".Register("+strconv.Quote(f.Rel)+", "+itoa(n)+", "+itoa(c.probes)+")\n"...)
	out = append(out, twins...)
	res.Out = out
	res.shift = hdr.Len()
	res.ranges = r.ranges
	return res
}
