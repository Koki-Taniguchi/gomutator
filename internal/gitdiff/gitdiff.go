// Package gitdiff finds the lines changed since a git ref.
package gitdiff

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Changes are the changed lines per file, relative to the directory the diff
// was taken in (slash separated).
type Changes struct {
	Ranges map[string][][2]int // inclusive line ranges on the new side
	Whole  map[string]bool     // untracked files: every line changed
}

// Touches reports whether lines start..end of file changed.
func (c *Changes) Touches(file string, start, end int) bool {
	if c.Whole[file] {
		return true
	}
	for _, r := range c.Ranges[file] {
		if r[0] <= end && start <= r[1] {
			return true
		}
	}
	return false
}

var hunk = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// gitEnvLeftOut are the variables of git's environment that change what
// Diff's command lines print: the pathspec ones (literal or without globs, a
// "*.go" matches no file; with globs, its * stops at a slash; in any case, it
// matches X.GO, which go build does not take), and GIT_DIFF_OPTS, which
// wins over -U0. The others choose the repository, its configuration and
// attributes, as the user means them to.
var gitEnvLeftOut = []string{"GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS", "GIT_DIFF_OPTS"}

// attrStates are what git check-attr prints for an attribute set, unset
// (-filter) or not given; a filter can be named so too.
var attrStates = []string{"set", "unset", "unspecified"}

// Diff returns the changes of the working tree in dir against ref, including
// untracked files. Only Go files count: the mutants are in them (a large file
// of another kind, as text, would only be read past).
func Diff(ctx context.Context, dir, ref string) (*Changes, error) {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(gitEnvLeftOut, name)
	})
	git := func(stdin string, args ...string) ([]byte, error) { // args[0] and ref name it in an error
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git %s %s: %w\n%s", args[0], ref, err, stderr.String())
		}
		return out, nil
	}
	// No context, no hunks joined over context lines (diff.interHunkContext),
	// the lines of the files themselves, not of a textconv filter, and lines
	// of a file marked binary too.
	out, err := git("", "diff", "--relative", "--no-color", "--no-ext-diff", "--no-textconv", "--text", "--no-prefix", "-M", "-U0", "--inter-hunk-context=0", ref, "--", "*.go")
	if err != nil {
		return nil, err
	}
	c := Parse(out)
	// The files changed, by name: a file renamed or copied, which can change
	// the build (b_windows.go to b_darwin.go) with no hunk, counts as changed
	// all over; so does a link (mode 120000) that changed, whose line in the
	// diff is what it points to.
	out, err = git("", "diff", "--relative", "--raw", "-z", "-M", ref, "--", "*.go")
	if err != nil {
		return nil, err
	}
	var changed strings.Builder
	f := nul(out)
	for i := 0; i+1 < len(f); i++ {
		meta := strings.Fields(f[i]) // ":100644 120000 <old> <new> T"
		i++
		if s := meta[len(meta)-1]; s[0] == 'R' || s[0] == 'C' { // old name, new name
			i++
			c.Whole[f[i]] = true
		}
		if meta[0] == ":120000" || meta[1] == "120000" {
			c.Whole[f[i]] = true
		}
		changed.WriteString(f[i] + "\x00")
	}
	// A clean filter can change the lines git compares (one that drops the
	// first): a changed file with a driver that has one counts as changed
	// all over. The keys alone, which hold no line break (a value can), the
	// driver's name before the last dot (it can hold a space, a dot).
	out, err = git("", "config", "-z", "--name-only", "--get-regexp", `^filter\..*\.(clean|process)$`)
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 1 {
		out, err = nil, nil // none configured
	}
	if err != nil {
		return nil, err
	}
	drivers := map[string]bool{}
	for _, key := range nul(out) {
		name := strings.TrimPrefix(key, "filter.")
		if i := strings.LastIndexByte(name, '.'); i >= 0 {
			drivers[name[:i]] = true
		}
	}
	out, err = git(changed.String(), "check-attr", "-z", "--stdin", "filter")
	if err != nil {
		return nil, err
	}
	f = strings.Split(string(out), "\x00") // path, attribute, value
	for i := 0; i+2 < len(f); i += 3 {
		if drivers[f[i+2]] && !slices.Contains(attrStates, f[i+2]) {
			c.Whole[f[i]] = true
		}
	}
	// A driver named as a state check-attr prints ("unset" for -filter
	// too): the files whose filter is that name, as a pathspec tells them
	// apart (its value takes letters, digits, "-" and "_" only).
	var named []string
	for _, s := range attrStates {
		if drivers[s] {
			named = append(named, ":(attr:filter="+s+")*.go")
		}
	}
	if named != nil {
		out, err = git("", append([]string{"diff", "--relative", "--name-only", "-z", ref, "--"}, named...)...)
		if err != nil {
			return nil, err
		}
		for _, n := range nul(out) {
			c.Whole[n] = true
		}
	}
	// -z: the names as they are, not quoted.
	out, _ = git("", "ls-files", "-z", "--others", "--exclude-standard") // none if it fails: no file counts as untracked
	for _, n := range nul(out) {
		c.Whole[n] = true
	}
	if err := linkedFiles(git, ref, dir, c); err != nil {
		return nil, err
	}
	return c, nil
}

// nul splits git's -z output into its names.
func nul(out []byte) []string {
	if len(out) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// gitFunc runs git with stdin and args (Diff's git).
type gitFunc func(stdin string, args ...string) ([]byte, error)

// linkedFiles counts as changed all over the Go files that are links (git
// tracks what they point to, and diffs that) whose file, or a link on the
// way to it, changed, or is one git does not track (outside the repository,
// ignored), whose changes it does not see. Git is asked about those paths
// only (a file elsewhere whose clean filter fails stops nothing), all the
// links' together (states).
func linkedFiles(git gitFunc, ref, dir string, c *Changes) error {
	out, err := git("", "ls-files", "-s", "-z", "--", "*.go")
	if err != nil {
		return err
	}
	var links []string
	for _, e := range nul(out) { // "<mode> <object> <stage>\t<name>"
		if mode, name, ok := strings.Cut(e, "\t"); ok && strings.HasPrefix(mode, "120000 ") && !c.Whole[name] {
			links = append(links, name)
		}
	}
	if links == nil {
		return nil
	}
	out, err = git("", "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	top, err := filepath.EvalSymlinks(strings.TrimSuffix(string(out), "\n"))
	if err != nil {
		return err
	}
	d := disk{}
	top = d.spellings(top)[0] // a directory: no hard link has its name
	ways := map[string][]string{}
	var all []string
	for _, l := range links {
		rels, ok := d.way(top, filepath.Join(dir, filepath.FromSlash(l)))
		if !ok {
			c.Whole[l] = true
			continue
		}
		ways[l] = rels
		all = append(all, rels...)
	}
	slices.Sort(all)
	tracked, changed, err := states(git, ref, slices.Compact(all))
	if err != nil {
		return err
	}
	for l, rels := range ways {
		if slices.ContainsFunc(rels, func(r string) bool { return !tracked[r] || changed[r] }) {
			c.Whole[l] = true
		}
	}
	return nil
}

// way returns the paths, relative to top (slash separated), the link at
// path goes through to its file, as the system resolves it (resolve), each
// spelled as git names it (spellings: more than one where the directory
// holds other names of the file that the spelling does not tell apart). ok
// is false where it cannot be followed (a link to nothing, a loop), or
// leaves the repository.
func (d disk) way(top, path string) (rels []string, ok bool) {
	visited, ok := resolve(path)
	if !ok {
		return nil, false
	}
	for _, p := range visited {
		for _, s := range d.spellings(p) {
			rel, err := filepath.Rel(top, s)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil, false
			}
			rels = append(rels, filepath.ToSlash(rel))
		}
	}
	return rels, true
}

// specBytes bounds the pathspecs of one git command line (Windows takes
// 32767 characters).
const specBytes = 16 << 10

// states asks git which of paths (relative to the top, slash separated) it
// tracks, and which changed since ref in the working tree. Git prints its
// names of the files it tracks, which can be spelled otherwise than the
// paths given (it composes accented letters a macOS directory holds
// decomposed, core.precomposeunicode, as it does the pathspecs): the paths
// that are so, or untracked, are asked about one at a time; the others
// together, in as few commands as command lines of specBytes take (two for
// a few hundred paths).
func states(git gitFunc, ref string, paths []string) (tracked, changed map[string]bool, err error) {
	tracked, changed = map[string]bool{}, map[string]bool{}
	spec := func(p string) string { return ":(top,literal)" + p }
	var named []string // the paths git tracks as they are spelled
	for rest := paths; len(rest) > 0; {
		specs := chunk(&rest, spec)
		out, err := git("", append([]string{"ls-files", "-z", "--full-name", "--"}, specs...)...)
		if err != nil {
			return nil, nil, err
		}
		names := map[string]bool{}
		for _, n := range nul(out) {
			names[n] = true
		}
		for _, s := range specs {
			if p := strings.TrimPrefix(s, ":(top,literal)"); names[p] {
				named = append(named, p)
			}
		}
	}
	for _, p := range named {
		tracked[p] = true
	}
	// Changed by content, each by its own name (no rename pairs it with
	// another: diff.renames), named from the top whatever diff.relative says.
	for rest := named; len(rest) > 0; {
		out, err := git("", append([]string{"diff", "--name-only", "-z", "--no-relative", "--no-renames", "--no-color", "--no-ext-diff", "--no-textconv", ref, "--"}, chunk(&rest, spec)...)...)
		if err != nil {
			return nil, nil, err
		}
		for _, n := range nul(out) {
			changed[n] = true
		}
	}
	exit := func(err error) int {
		var e *exec.ExitError
		if errors.As(err, &e) {
			return e.ExitCode()
		}
		return -1
	}
	for _, p := range paths {
		if tracked[p] {
			continue
		}
		if _, err := git("", "ls-files", "-z", "--error-unmatch", "--", spec(p)); exit(err) == 1 {
			continue // untracked
		} else if err != nil {
			return nil, nil, err
		}
		tracked[p] = true
		_, err := git("", "diff", "--quiet", "--no-ext-diff", "--no-textconv", ref, "--", spec(p))
		switch {
		case exit(err) == 1:
			changed[p] = true
		case err != nil:
			return nil, nil, err
		}
	}
	return tracked, changed, nil
}

// chunk takes from the front of paths, as pathspecs (spec), as many as one
// command line of specBytes holds, at least one.
func chunk(paths *[]string, spec func(string) string) []string {
	var specs []string
	size := 0
	for len(*paths) > 0 {
		s := spec((*paths)[0])
		if specs != nil && size+len(s) > specBytes {
			break
		}
		specs, size, *paths = append(specs, s), size+len(s), (*paths)[1:]
	}
	return specs
}

// resolve follows path as the system does, a name at a time: a link's
// target goes in its place (a ".." after it goes up from where it leads,
// not from where the link is), and returns the links on the way and the
// file it ends at, as physical paths (no link in their directories). ok is
// false where a name is missing, or after too many links (a loop).
func resolve(path string) (visited []string, ok bool) {
	cur, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, false
	}
	todo := []string{filepath.Base(path)}
	for hops := 0; len(todo) > 0; {
		name := todo[0]
		todo = todo[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, name)
		st, err := os.Lstat(next)
		if err != nil {
			return nil, false
		}
		if st.Mode()&fs.ModeSymlink == 0 {
			cur = next
			if len(todo) == 0 {
				visited = append(visited, next)
			}
			continue
		}
		if hops++; hops > 255 {
			return nil, false
		}
		visited = append(visited, next)
		to, err := os.Readlink(next)
		if err != nil {
			return nil, false
		}
		if filepath.IsAbs(to) {
			vol := filepath.VolumeName(to)
			cur, to = vol+string(filepath.Separator), to[len(vol):]
		}
		todo = append(strings.Split(filepath.ToSlash(to), "/"), todo...)
	}
	return visited, true
}

// dirInfo caches the names of a directory read once, case-folded buckets,
// and lazily-populated os.Lstat results so symlink spelling resolution stays
// linear in the number of links per directory.
type dirInfo struct {
	have   map[string]bool
	folded map[string][]string
	infos  map[string]os.FileInfo
	byID   map[fileKey][]string
	all    bool
}

// disk holds the directories spellings looked in, read once (nil entry for
// one that could not be read).
type disk map[string]*dirInfo

// spellings spells the absolute path p as its directories hold its names:
// on a file system that does not tell names apart by case or by how an
// accented letter is composed (macOS), a path can spell them otherwise than
// the names on disk, which git names files by. Where a directory does not
// hold a name as spelled, it holds the file by another name: the one that
// differs only by case, if one does (two names that differ by case alone
// cannot both be there); else every name there of the file, which a hard
// link can give others in the directory, so that git is asked about each.
// A name not found stays as it is.
func (d disk) spellings(p string) []string {
	vol := filepath.VolumeName(p)
	paths := []string{vol + string(filepath.Separator)}
	for _, name := range strings.Split(filepath.ToSlash(p[len(vol):]), "/") {
		if name == "" {
			continue
		}
		var next []string
		for _, cur := range paths {
			for _, n := range d.names(cur, name) {
				next = append(next, filepath.Join(cur, n))
			}
		}
		paths = next
	}
	return paths
}

// foldKey returns a canonical Unicode case-folding key so strings.EqualFold(a, b)
// implies foldKey(a) == foldKey(b), enabling O(1) lookup even for runes where
// strings.ToLower differs from SimpleFold (e.g. 'ſ' vs 's').
func foldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x80 {
			if 'A' <= r && r <= 'Z' {
				r += 'a' - 'A'
			}
			b.WriteByte(byte(r))
			continue
		}
		minR := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < minR {
				minR = f
			}
		}
		b.WriteRune(minR)
	}
	return b.String()
}

// names returns the names in directory dir of the file dir/name (spellings).
func (d disk) names(dir, name string) []string {
	info, read := d[dir]
	if !read {
		if ents, err := os.ReadDir(dir); err == nil {
			info = &dirInfo{
				have:   make(map[string]bool, len(ents)),
				folded: make(map[string][]string, len(ents)),
				infos:  map[string]os.FileInfo{},
			}
			for _, e := range ents {
				n := e.Name()
				info.have[n] = true
				fk := foldKey(n)
				info.folded[fk] = append(info.folded[fk], n)
			}
		}
		d[dir] = info
	}
	if info == nil || info.have[name] {
		return []string{name}
	}
	want, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return []string{name}
	}
	lstat := func(n string) (os.FileInfo, bool) {
		if st, ok := info.infos[n]; ok {
			return st, st != nil
		}
		st, err := os.Lstat(filepath.Join(dir, n))
		if err != nil {
			info.infos[n] = nil
			return nil, false
		}
		info.infos[n] = st
		return st, true
	}
	if cands := info.folded[foldKey(name)]; len(cands) > 0 {
		var folded []string
		for _, n := range cands {
			if st, ok := lstat(n); ok && os.SameFile(st, want) && strings.EqualFold(n, name) {
				folded = append(folded, n)
			}
		}
		if len(folded) == 1 {
			return folded
		}
	}
	if !info.all {
		info.byID = map[fileKey][]string{}
		for n := range info.have {
			if st, ok := lstat(n); ok {
				if id, hasID := fileID(st); hasID {
					info.byID[id] = append(info.byID[id], n)
				}
			}
		}
		for id := range info.byID {
			slices.Sort(info.byID[id])
		}
		info.all = true
	}
	if wantID, hasID := fileID(want); hasID {
		if same := info.byID[wantID]; len(same) > 0 {
			return same
		}
		return []string{name}
	}
	var same, folded []string
	for n, st := range info.infos {
		if st != nil && os.SameFile(st, want) {
			same = append(same, n)
			if strings.EqualFold(n, name) {
				folded = append(folded, n)
			}
		}
	}
	switch {
	case len(folded) == 1:
		return folded
	case same == nil:
		return []string{name}
	}
	slices.Sort(same)
	return same
}

// Parse parses a unified diff produced with --no-prefix.
func Parse(diff []byte) *Changes {
	c := &Changes{Ranges: map[string][][2]int{}, Whole: map[string]bool{}}
	file := ""
	// Lines of the hunk still to come on each side: its lines, whatever
	// they start with ("-" old, "+" new, " " context on both).
	oldLeft, newLeft := 0, 0
	for l := range bytes.Lines(diff) { // a line of any length
		line := strings.TrimSuffix(string(l), "\n")
		if oldLeft > 0 || newLeft > 0 {
			switch {
			case strings.HasPrefix(line, "-"):
				oldLeft--
			case strings.HasPrefix(line, "+"):
				newLeft--
			case strings.HasPrefix(line, " "):
				oldLeft--
				newLeft--
			} // "\ No newline at end of file" is neither side's
			continue
		}
		switch {
		case strings.HasPrefix(line, "+++ "):
			// git ends a name with a space in it with a tab.
			file = strings.TrimSuffix(strings.TrimPrefix(line, "+++ "), "\t")
			if file == "/dev/null" {
				file = ""
			}
			if uq, err := strconv.Unquote(file); err == nil {
				file = uq
			}
		default:
			m := hunk.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			count := func(s string) int { // a count left out is 1
				if s == "" {
					return 1
				}
				n, _ := strconv.Atoi(s)
				return n
			}
			n := count(m[3])
			oldLeft, newLeft = count(m[1]), n
			if file == "" {
				continue
			}
			start, _ := strconv.Atoi(m[2])
			if n == 0 {
				// Lines removed after line start: the code around the gap changed.
				c.Ranges[file] = append(c.Ranges[file], [2]int{start, start + 1})
				continue
			}
			c.Ranges[file] = append(c.Ranges[file], [2]int{start, start + n - 1})
		}
	}
	return c
}
