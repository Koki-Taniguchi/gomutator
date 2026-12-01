// Package gitdiff finds the lines changed since a git ref.
package gitdiff

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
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

// Diff returns the changes of the working tree in dir against ref, including
// untracked files. Only Go files count: the mutants are in them (a large file
// of another kind, as text, would only be read past).
func Diff(ctx context.Context, dir, ref string) (*Changes, error) {
	git := func(stdin string, args ...string) ([]byte, error) { // args[0] and ref name it in an error
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(stdin)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git %s %s: %v\n%s", args[0], ref, err, stderr.String())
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
	// all over.
	out, err = git("", "diff", "--relative", "--name-status", "-z", "-M", ref, "--", "*.go")
	if err != nil {
		return nil, err
	}
	var changed strings.Builder
	f := strings.Split(string(out), "\x00")
	for i := 0; i < len(f)-1; i++ {
		status := f[i]
		if status[0] == 'R' || status[0] == 'C' { // old name, new name
			i += 2
			c.Whole[f[i]] = true
		} else {
			i++
		}
		changed.WriteString(f[i] + "\x00")
	}
	// A clean filter can change the lines git compares (one that drops the
	// first): a changed file with a driver that has one counts as changed
	// all over. The driver's name can be any word, "unset" too, which
	// check-attr also prints for an attribute unset: what decides is that
	// the driver is configured.
	out, err = git("", "config", "--get-regexp", `^filter\..*\.(clean|process)$`)
	if err != nil {
		out = nil // none configured (git config exits 1)
	}
	drivers := map[string]bool{}
	for l := range strings.Lines(string(out)) {
		key, _, _ := strings.Cut(l, " ")
		key = strings.TrimPrefix(key, "filter.")
		drivers[key[:strings.LastIndexByte(key, '.')]] = true
	}
	out, err = git(changed.String(), "check-attr", "-z", "--stdin", "filter")
	if err != nil {
		return nil, err
	}
	f = strings.Split(string(out), "\x00") // path, attribute, value
	for i := 0; i+2 < len(f); i += 3 {
		if drivers[f[i+2]] {
			c.Whole[f[i]] = true
		}
	}
	// -z: the names as they are, not quoted.
	out, _ = git("", "ls-files", "-z", "--others", "--exclude-standard") // none if it fails: no file counts as untracked
	for l := range strings.SplitSeq(string(out), "\x00") {
		if l != "" {
			c.Whole[l] = true
		}
	}
	return c, nil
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
