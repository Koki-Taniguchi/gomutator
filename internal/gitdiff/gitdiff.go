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
// untracked files.
func Diff(ctx context.Context, dir, ref string) (*Changes, error) {
	// No context, no hunks joined over context lines (diff.interHunkContext),
	// and the lines of the files themselves, not of a textconv filter.
	cmd := exec.CommandContext(ctx, "git", "diff", "--relative", "--no-color", "--no-ext-diff", "--no-textconv", "--no-prefix", "-M", "-U0", "--inter-hunk-context=0", ref, "--")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git diff %s: %v\n%s", ref, err, stderr.String())
	}
	c := Parse(out)
	// -z: the names as they are, not quoted.
	cmd = exec.CommandContext(ctx, "git", "ls-files", "-z", "--others", "--exclude-standard")
	cmd.Dir = dir
	out, _ = cmd.Output() // none if it fails: no file counts as untracked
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
