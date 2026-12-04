package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// affectedTests returns the tests whose coverage has to be collected again:
// new or changed tests, and tests that ran a function (or a package's
// declarations) that changed since the last run.
func (e *engine) affectedTests() map[string]bool {
	c := e.staleCode()
	affected := map[string]bool{}
	for _, ip := range e.order {
		// With --no-cache the snapshot is empty: every binary is stale.
		old := e.snap.Binaries[ip]
		all := c.staleBinary(old, e.binModules(ip), e.readsChanged) || collectsAgain(old)
		for _, t := range e.pkgs[ip].tests {
			id := testID(ip, t.Name)
			if all || c.staleTest(e.snap.Tests[id], t.Hash) {
				affected[id] = true
			}
		}
	}
	return affected
}

// staleCode is what changed in the module since the snapshot.
type staleCode struct {
	scopes map[string]bool // functions changed, or with mutants they did not have
	dirs   map[string]bool // package directories (relative) whose declarations changed
}

// staleCode compares the snapshot with the module now.
func (e *engine) staleCode() staleCode {
	c := staleCode{scopes: map[string]bool{}, dirs: map[string]bool{}}
	oldKeys := map[string]bool{}
	for ip, ps := range e.snap.Packages {
		d := e.pkgs[ip]
		for _, f := range ps.Files {
			for _, s := range f.Scopes {
				if e.scopeHash[s.Key] != s.Hash {
					c.scopes[s.Key] = true
				}
			}
			for _, m := range f.Mutants {
				oldKeys[m.Key] = true
			}
			// A package no longer mutated: what its declarations were is unknown.
			if d == nil || !d.target {
				c.dirs[path.Dir(f.Rel)] = true
			}
		}
	}
	for ip, d := range e.pkgs {
		// A function with mutants it did not have (a removed gomutator:ignore
		// comment) has the same hash; its tests' coverage lacks them.
		for _, f := range d.files {
			for _, m := range f.Mutants {
				if !oldKeys[m.Key] {
					c.scopes[m.Scope] = true
				}
			}
		}
		if old := e.snap.Packages[ip]; d.target && (old == nil || old.DeclHash != d.declHash) {
			c.dirs[e.rel(d.list.Dir)] = true
		}
	}
	return c
}

// touch reports whether code in scopes or files changed.
func (c staleCode) touch(scopes, files []string) bool {
	for _, s := range scopes {
		file, _, _ := strings.Cut(s, "#")
		if c.scopes[s] || c.dirs[path.Dir(file)] {
			return true
		}
	}
	return slices.ContainsFunc(files, func(f string) bool { return c.dirs[path.Dir(f)] })
}

// staleBinary reports whether all the tests of a binary collect coverage
// again: it did not run before (bin is nil), the modules it links or what its
// tests read outside the module changed (modules, readsChanged), or code its
// initialization ran, which is credited to every test; or its records missed
// the end of TestMain (Partial), or its test log what processes its tests
// started read, or what a second m.Run() did (Children).
func (c staleCode) staleBinary(bin *BinaryState, modules string, readsChanged func(map[string]string) bool) bool {
	return bin == nil || bin.Partial || bin.Children || bin.Modules != modules || readsChanged(bin.Reads) || c.touch(bin.Scopes, bin.Files)
}

// collectsAgain reports whether the binary's records of the dry run do not
// hold all that its tests depend on, so that it collects coverage again at
// every run: they stop at m.Run() (Partial), or processes its tests started
// read what no test log has (Children, Kids).
func collectsAgain(b *BinaryState) bool {
	return b.Partial || b.Children || b.Kids
}

// staleTest reports whether a test of a binary that did not change collects
// coverage again: a new test (old is nil), a changed one, or one that ran
// changed code.
func (c staleCode) staleTest(old *TestState, hash string) bool {
	return old == nil || old.Hash != hash || c.touch(old.Scopes, nil)
}

type dryTest struct {
	reached, infected, scopes map[string]struct{}
}

type dryResult struct {
	tests     map[string]*dryTest
	order     []string // test names in the order of their records
	subDurs   map[string]float64
	counts    map[string]int64
	durations map[string]float64
	wall      float64
	reads     map[string]bool // what the tests read (testLogReads)
	partial   bool            // the records were written at m.Run(): TestMain ended another way; or they are not the first program's (replaced)
	replaced  bool            // another program was the binary's process before the one that wrote the records (the host's M): its records and its test log are gone
	children  bool            // the tests started instrumented processes
	kids      bool            // the binary started a process, waited for or not (the host's K): which of its tests did, or read what it wrote, is not known
	started   bool            // the binary may start a process (commands) and the test log names a program (startedProcess): where the system does not tell the host of the processes
	again     bool            // m.Run() called again, or maybe unseen (Unseen): the test log may miss a call's reads
	unlogged  bool            // no test log to read (TestMain removed it)
}

// dryRun collects coverage for the affected tests and carries over the
// coverage of the others.
func (e *engine) dryRun(ctx context.Context, affected map[string]bool) error {
	e.affected = affected
	byPkg := e.affectedByPkg(affected)
	e.keepCoverage(affected, byPkg)
	if len(byPkg) == 0 {
		return nil
	}
	pkgs := slices.Sorted(maps.Keys(byPkg))
	ntests := 0
	for _, names := range byPkg {
		ntests += len(names)
	}
	bins, err := e.build(ctx, pkgs)
	if err != nil {
		return err
	}
	e.bins = bins
	dryStart := time.Now()
	e.logf("dry run: %d tests in %d packages", ntests, len(pkgs))
	var mu sync.Mutex
	var firstErr error
	// Each concurrent dry run gets its own worker number.
	workers := make(chan int, e.cfg.Jobs)
	for w := 0; w < e.cfg.Jobs; w++ {
		workers <- w
	}
	var wg sync.WaitGroup
	for _, ip := range pkgs {
		names := byPkg[ip]
		d := e.pkgs[ip]
		oldBin := e.snap.Binaries[ip]
		hasBinState := oldBin != nil && (len(oldBin.Reads) > 0 || collectsAgain(oldBin))
		if d.opaqueMain || d.sharedState || hasBinState || len(names) == len(d.tests) {
			names = nil // all of them: no filter to match
		}
		wg.Add(1)
		worker := <-workers
		go func(ip string, names []string) {
			defer wg.Done()
			defer func() { workers <- worker }()
			dr, err := e.runDry(ctx, ip, bins[ip], names, worker)
			if err != nil && names != nil && errors.Is(err, ErrBaseline) {
				// Subset dry run can fail when an affected test relies on an
				// earlier unaffected test's setup: retry the whole binary.
				names = nil
				dr, err = e.runDry(ctx, ip, bins[ip], nil, worker)
			} else if err == nil && names != nil && e.subsetDroppedCoverage(ip, names, dr) {
				// Subset dry run lost previously recorded coverage (e.g. a test
				// short-circuited without an earlier test's state): re-measure
				// the whole binary in full-suite order.
				names = nil
				dr, err = e.runDry(ctx, ip, bins[ip], nil, worker)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			mergeNames := byPkg[ip]
			if names == nil {
				mergeNames = make([]string, 0, len(e.pkgs[ip].tests))
				for _, t := range e.pkgs[ip].tests {
					mergeNames = append(mergeNames, t.Name)
				}
			}
			e.mergeDry(ip, mergeNames, dr)
		}(ip, names)
	}
	wg.Wait()
	e.result.Timing.DryRun = time.Since(dryStart)
	return firstErr
}

// subsetDroppedCoverage reports whether a subset dry run for names in ip lost
// any still-existing reached/infected mutant or scope entry that those tests
// previously covered, which can happen when an affected test depends on state
// prepared by an earlier unaffected test.
func (e *engine) subsetDroppedCoverage(ip string, names []string, dr *dryResult) bool {
	curMutants := map[string]bool{}
	for _, m := range e.allMutants() {
		curMutants[m.Key] = true
	}
	for _, n := range names {
		old := e.snap.Tests[testID(ip, n)]
		if old == nil {
			continue
		}
		dt := dr.tests[n]
		for _, k := range old.Reached {
			if !curMutants[k] {
				continue
			}
			if dt == nil {
				return true
			}
			if _, ok := dt.reached[k]; !ok {
				return true
			}
		}
		for _, k := range old.Infected {
			if !curMutants[k] {
				continue
			}
			if dt == nil {
				return true
			}
			if _, ok := dt.infected[k]; !ok {
				return true
			}
		}
		for _, s := range old.Scopes {
			if e.scopeHash[s] == "" {
				continue
			}
			if dt == nil {
				return true
			}
			if _, ok := dt.scopes[s]; !ok {
				return true
			}
		}
	}
	return false
}

// affectedByPkg returns the names of the affected tests by package, in the
// order of the package's tests.
func (e *engine) affectedByPkg(affected map[string]bool) map[string][]string {
	byPkg := map[string][]string{}
	for _, ip := range e.order {
		for _, t := range e.pkgs[ip].tests {
			if affected[testID(ip, t.Name)] {
				byPkg[ip] = append(byPkg[ip], t.Name)
			}
		}
	}
	return byPkg
}

// keepCoverage carries over from the snapshot the coverage of the tests not
// affected (with the test's current position and hash), that of the binaries
// none of whose tests run again (byPkg), and the dry run's hit counts.
func (e *engine) keepCoverage(affected map[string]bool, byPkg map[string][]string) {
	for _, ip := range e.order {
		for _, t := range e.pkgs[ip].tests {
			id := testID(ip, t.Name)
			if old := e.snap.Tests[id]; old != nil && !affected[id] {
				c := *old
				c.Pkg, c.Name, c.File, c.Line, c.Hash = t.Pkg, t.Name, t.File, t.Line, t.Hash
				e.next.Tests[id] = &c
			}
		}
		if old := e.snap.Binaries[ip]; old != nil && len(byPkg[ip]) == 0 {
			e.next.Binaries[ip] = old
		}
	}
	for k, ms := range e.snap.Mutants {
		e.hits[k] = ms.Hits
	}
}

func runFilter(names []string) string {
	return "^(" + strings.Join(names, "|") + ")$"
}

// dryName is the name of ip's dry-run records: readable, bounded so
// "<name>.txt.child.<pid>" stays well below filesystem component limits
// (Codex review 28, 2), and distinct for import paths that read the same
// (a/b.c and a/b/c).
func dryName(ip string) string {
	s := strings.NewReplacer("/", "_", ".", "_", " ", "_").Replace(ip)
	if len(s) > 64 {
		n := 64
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	return s + "-" + hashStrings(ip)
}

// makeChildDryDir creates a sticky world-writable directory under /tmp for
// dry-run child processes whose credentials cannot write into the engine's
// cache directory (e.g. a dropped-UID service child on Linux; Codex review 28, 2).
// It always uses /tmp rather than os.TempDir() ($TMPDIR) so a test inspecting a
// dedicated TMPDIR never observes an extra directory during dry runs (Codex
// review 29, 1) and a private-ancestor TMPDIR cannot block dropped-UID children
// (Codex review 29, 4).
func makeChildDryDir() (string, error) {
	if runtime.GOOS == "windows" {
		return "", nil
	}
	st, err := os.Stat("/tmp")
	if err != nil || !st.IsDir() {
		return "", err
	}
	dir, err := os.MkdirTemp("/tmp", "gomutator-dry-*")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(dir, os.ModeSticky|0o777); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// dryTimeout limits a dry run's tests (-test.timeout); the process gets a
// minute more, for what the test timeout does not cover (a TestMain that
// hangs before m.Run).
const dryTimeout = time.Hour

func (e *engine) runDry(ctx context.Context, ip, bin string, names []string, worker int) (*dryResult, error) {
	d := e.pkgs[ip]
	out := filepath.Join(e.cache, "dry", dryName(ip)+".txt")
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return nil, err
	}
	// Records and a test log left from an earlier run would be read as
	// this run's; and the file the binary makes as it starts (rt.go, Live)
	// would have it take itself for a program that replaced another.
	old, err := childRecords(out)
	if err != nil {
		return nil, err
	}
	testLog := strings.TrimSuffix(out, ".txt") + ".log"
	for _, f := range append(old, out, out+".live", testLog) {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	// Without -test.v, as go test runs them: testing.Verbose() must not hold
	// in the dry run only (a test that returns when it does would reach
	// nothing here, and its mutants). How long each test ran is in the
	// records instead of the output.
	args := []string{"-test.count=1", "-test.paniconexit0"}
	if !d.readsFlags {
		// One test at a time, for the record of who reached what. Not
		// where the tests may read the flag: one that goes on only with
		// the value the other runs have would reach nothing here, and its
		// mutants would pass for not covered. There the tests run as many
		// at a time as in the other runs, and a hit counts for every test
		// that runs when it happens (the host's rule).
		args = append(args, "-test.parallel=1")
	}
	args = append(args, "-test.timeout="+dryTimeout.String(), "-test.testlogfile="+testLog)
	if names != nil {
		args = append(args, "-test.run="+runFilter(names))
	}
	var childOutPrefix string
	if d.commands {
		if childDir, err := makeChildDryDir(); err == nil && childDir != "" {
			defer func() { _ = os.RemoveAll(childDir) }()
			childOutPrefix = filepath.Join(childDir, "c")
		}
	}
	env := append(e.workerEnv(worker), "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT="+out, "GOMUTATOR_TESTLOG="+testLog)
	if childOutPrefix != "" {
		env = append(env, "GOMUTATOR_CHILD_OUT="+childOutPrefix)
	}
	start := time.Now()
	e.processes.Add(1)
	r := e.runBin(ctx, bin, e.testFlags(args), d.list.Dir, env, dryTimeout+time.Minute)
	wall := time.Since(start).Seconds()
	if r.err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if r.timedOut {
		return nil, fmt.Errorf("%s: the dry run did not end within %s (a TestMain that does not reach m.Run?)\n%s", ip, dryTimeout+time.Minute, r.tail())
	}
	// Of the binary's tests: a test can pass on what a test binary it runs
	// prints.
	var own []string
	for _, t := range d.tests {
		own = append(own, t.Name)
	}
	r.selectedOnly(own)
	if r.exit != 0 || r.err != nil {
		// The tests the host recorded as failed when they ended, where its
		// records are whole: the output's names can be lines a test (or
		// TestMain) printed. An example fails after it returned, by its
		// output, which the host does not see: when no normal test failed,
		// those output Example names are reported as failing; when normal
		// tests already failed, any Example names from stdout are listed
		// separately as unconfirmed candidates (Codex review 25, 12).
		var exampleCand []string
		if names, whole := failedInDry(out); whole {
			for _, n := range r.failed {
				if strings.HasPrefix(n, "Example") && !slices.Contains(names, n) {
					exampleCand = append(exampleCand, n)
				}
			}
			if len(names) == 0 && len(exampleCand) > 0 {
				r.failed = exampleCand
				exampleCand = nil
			} else {
				r.failed = names
			}
			r.selectedOnly(own)
		}
		failing := ""
		if len(r.failed) > 0 {
			failing = "; failing tests: " + strings.Join(r.failed, ", ")
		}
		if len(exampleCand) > 0 {
			failing += "\npossible failing examples (from output): " + strings.Join(exampleCand, ", ")
		}
		return nil, fmt.Errorf("%s: %w (exit %d)%s\n%s", ip, ErrBaseline, r.exit, failing, r.tail())
	}
	dr, err := e.parseDry(out, childOutPrefix)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", ip, err)
	}
	dr.wall = wall
	var logged bool
	dr.reads, logged = e.testLogReads(testLog, d.list.Dir, worker)
	dr.unlogged = !logged
	// A command the tests started may have left no records of its own.
	dr.started = d.commands && e.startedProcess(testLog, d.list.Dir, worker)
	return dr, nil
}

// failedInDry returns the top-level tests the dry run's records name as
// failed ("X <test>" lines, which the host writes for the tests testing had
// as failed when they ended), and whether the records are whole: written to
// their end (E) once the tests were done, not provisional (P). Records that
// are not (a binary that ended at a panic or an exit wrote none, or not
// all) name none: the caller keeps the names of the output then. Whole
// records name no failure testing decides after the test's cleanups (a data
// race) or outside the tests (an example, TestMain).
func failedInDry(path string) (names []string, whole bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case strings.HasPrefix(line, "X "):
			names = append(names, line[2:])
		case line == "P":
			return nil, false
		case line == "E":
			whole = true
		}
	}
	if !whole {
		return nil, false
	}
	return names, true
}

func (e *engine) parseDry(path string, extraChild ...string) (*dryResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("dry run wrote no records (does the test binary exit before m.Run() returns, or run the tests other than by m.Run() in a test file, such as with goleak.VerifyTestMain?): %v", err)
	}
	defer func() { _ = f.Close() }() // read only
	dr := &dryResult{tests: map[string]*dryTest{}, counts: map[string]int64{}, durations: map[string]float64{}, subDurs: map[string]float64{}}
	var keys [][]string   // file index -> local -> mutant key
	var scopes [][]string // file index -> probe -> scope key
	// The runtime counts a site's evaluations at its first mutant (C), and
	// reaches the site's n mutants at once (H): width maps the first to n,
	// so that every mutant of the site gets the count.
	var width []map[int]int
	cur := newDryTest()
	dr.tests[""] = cur
	ended := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'F':
			parts := strings.SplitN(line, " ", 3)
			if len(parts) != 3 {
				return nil, fmt.Errorf("dry run records: malformed record %q", line)
			}
			ks, ss := e.localKeys(parts[2])
			keys = append(keys, ks)
			scopes = append(scopes, ss)
			width = append(width, map[int]int{})
		case 'T':
			name := strings.TrimPrefix(strings.TrimPrefix(line, "T"), " ")
			if dr.tests[name] == nil {
				dr.tests[name] = newDryTest()
				dr.order = append(dr.order, name)
			}
			cur = dr.tests[name]
		case 'H', 'I', 'S', 'C':
			p := strings.Fields(line)
			if len(p) != 4 {
				continue
			}
			fi, _ := strconv.Atoi(p[1])
			l, _ := strconv.Atoi(p[2])
			n, _ := strconv.ParseInt(p[3], 10, 64)
			if fi < 0 || fi >= len(keys) {
				continue
			}
			key := func(i int) string {
				if 0 <= i && i < len(keys[fi]) {
					return keys[fi][i]
				}
				return ""
			}
			switch line[0] {
			case 'H':
				for i := l; i < l+int(n); i++ {
					if k := key(i); k != "" {
						cur.reached[k] = struct{}{}
					}
				}
				width[fi][l] = max(width[fi][l], int(n))
			case 'I':
				if k := key(l); k != "" {
					cur.infected[k] = struct{}{}
				}
			case 'S':
				if 0 <= l && l < len(scopes[fi]) && scopes[fi][l] != "" {
					cur.scopes[scopes[fi][l]] = struct{}{}
				}
			case 'C':
				for i := l; i < l+max(width[fi][l], 1); i++ {
					if k := key(i); k != "" {
						dr.counts[k] += n
					}
				}
			}
		case 'D': // "D <nanoseconds> <test>": how long a test, or a first-level subtest, ran
			p := strings.SplitN(line, " ", 3)
			if len(p) != 3 {
				return nil, fmt.Errorf("dry run records: malformed record %q", line)
			}
			ns, _ := strconv.ParseInt(p[1], 10, 64)
			if secs := time.Duration(ns).Seconds(); strings.Contains(p[2], "/") {
				dr.subDurs[p[2]] = secs
			} else {
				dr.durations[p[2]] = secs
			}
		case 'K': // the binary started a process
			dr.kids = true
		case 'M': // what the program before this one reached and read is not known: every test runs for the mutants its binary links
			dr.replaced, dr.partial, dr.again = true, true, true
		case 'P':
			dr.partial = true
		case 'R':
			dr.again = true
		case 'E':
			ended = true
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if !ended {
		return nil, fmt.Errorf("dry run records are incomplete")
	}
	children, err := childRecords(path)
	if err != nil {
		return nil, err
	}
	for _, extra := range extraChild {
		if extra == "" {
			continue
		}
		more, err := childRecords(extra)
		if err != nil {
			return nil, err
		}
		children = append(children, more...)
	}
	for _, c := range children {
		if err := e.mergeChild(c, dr); err != nil {
			return nil, err
		}
	}
	dr.children = len(children) > 0
	return dr, nil
}

// linkedFiles returns the instrumented files linked into ip's test binary:
// those of the instrumented packages it links. The dry run's records name
// the files whose code ran only (the runtime knows of a file from there:
// its variable is not registered as the binary starts, which would be
// initialization the package did not have).
func (e *engine) linkedFiles(ip string) []string {
	var rels []string
	seen := map[string]bool{}
	for _, dep := range e.testDeps[ip] {
		dep = e.rowPkg(dep) // "p [p.test]": p built for the tests
		if d := e.pkgs[dep]; d != nil && !seen[dep] {
			seen[dep] = true
			for _, f := range d.files {
				rels = append(rels, f.Rel)
			}
		}
	}
	return rels
}

// childRecords returns the records of the processes the tests started
// (rt.go: out.child.<pid>), from the directory of out: its path is no
// pattern (filepath.Glob would read a [ in the cache's path as one).
func childRecords(out string) ([]string, error) {
	ents, err := os.ReadDir(filepath.Dir(out))
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, de := range ents {
		if de.Type().IsRegular() && strings.HasPrefix(de.Name(), filepath.Base(out)+".child.") {
			paths = append(paths, filepath.Join(filepath.Dir(out), de.Name()))
		}
	}
	return paths, nil
}

// localKeys maps an instrumented file's local indices to mutant keys and its
// probes to scope keys.
func (e *engine) localKeys(rel string) (keys, scopes []string) {
	fs := e.fileByRel[rel]
	if fs == nil {
		return nil, nil
	}
	for _, m := range fs.Mutants {
		if m.Local >= 0 {
			for len(keys) <= m.Local {
				keys = append(keys, "")
			}
			keys[m.Local] = m.Key
		}
	}
	for _, s := range fs.Scopes {
		if s.Probe >= 0 {
			for len(scopes) <= s.Probe {
				scopes = append(scopes, "")
			}
			scopes[s.Probe] = s.Key
		}
	}
	return keys, scopes
}

// mergeChild adds the records of a process the tests started (see rt.go) to
// the tests that were running when it started.
func (e *engine) mergeChild(path string, dr *dryResult) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }() // read only
	var cur []*dryTest
	var keys [][]string   // the child's file index -> local -> mutant key
	var scopes [][]string // the child's file index -> probe -> scope key
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		kind, rest, _ := strings.Cut(line, " ")
		switch kind {
		case "T":
			dt := dr.tests[rest]
			if dt == nil {
				dt = newDryTest()
				dr.tests[rest] = dt
				dr.order = append(dr.order, rest)
			}
			cur = append(cur, dt)
		case "F":
			// By its index, not by its place: a program that took the
			// process over (syscall.Exec) appends its own files, numbered
			// from 0 again, and the lines that follow are its.
			idx, rel, _ := strings.Cut(rest, " ")
			i, err := strconv.Atoi(idx)
			if err != nil || i < 0 || i > len(keys) {
				continue
			}
			if i == len(keys) {
				keys, scopes = append(keys, nil), append(scopes, nil)
			}
			keys[i], scopes[i] = e.localKeys(rel)
		case "H", "I", "S":
			p := strings.Fields(rest)
			if len(p) != 3 {
				continue
			}
			fi, _ := strconv.Atoi(p[0])
			l, _ := strconv.Atoi(p[1])
			n, _ := strconv.Atoi(p[2])
			if fi < 0 || fi >= len(keys) {
				continue
			}
			for _, dt := range cur {
				switch kind {
				case "H":
					for i := max(l, 0); i < l+n && i < len(keys[fi]); i++ {
						if k := keys[fi][i]; k != "" {
							dt.reached[k] = struct{}{}
						}
					}
				case "I":
					if 0 <= l && l < len(keys[fi]) && keys[fi][l] != "" {
						dt.infected[keys[fi][l]] = struct{}{}
					}
				case "S":
					if 0 <= l && l < len(scopes[fi]) && scopes[fi][l] != "" {
						dt.scopes[scopes[fi][l]] = struct{}{}
					}
				}
			}
		}
	}
	return sc.Err()
}

func newDryTest() *dryTest {
	return &dryTest{reached: map[string]struct{}{}, infected: map[string]struct{}{}, scopes: map[string]struct{}{}}
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (e *engine) mergeDry(ip string, names []string, dr *dryResult) {
	d := e.pkgs[ip]
	byName := map[string]*TestState{}
	for _, t := range d.tests {
		byName[t.Name] = t
	}
	var total float64
	for _, n := range names {
		t := byName[n]
		ts := &TestState{Pkg: ip, Name: n, File: t.File, Line: t.Line, Hash: t.Hash, Duration: dr.durations[n]}
		total += ts.Duration
		if dt := dr.tests[n]; dt != nil {
			ts.Reached, ts.Infected, ts.Scopes = keysOf(dt.reached), keysOf(dt.infected), keysOf(dt.scopes)
		}
		if ts.Duration >= slowTest {
			ts.Subs, ts.Body = subtests(n, dr)
		}
		e.next.Tests[testID(ip, n)] = ts
	}
	if dr.started || dr.kids {
		// Every test of the binary, the ones that did not run again too:
		// the test that waits for a process (where the system tells of it)
		// is not always the one that started it, nor the one that read what
		// it wrote.
		for _, t := range d.tests {
			if ts := e.next.Tests[testID(ip, t.Name)]; ts != nil {
				ts.Kids = true
			}
		}
	}
	st := dr.tests[""]
	startup := dr.wall - total
	if startup < 0 {
		startup = 0
	}
	reads := map[string]string{}
	if old := e.snap.Binaries[ip]; old != nil && len(names) < len(d.tests) {
		// The tests that did not run read what they read before: unchanged,
		// or they would have run (affectedTests).
		maps.Copy(reads, old.Reads)
	}
	for k := range dr.reads {
		reads[k] = e.readHash(k)
	}
	e.next.Binaries[ip] = &BinaryState{Files: e.linkedFiles(ip), Reached: keysOf(st.reached), Infected: keysOf(st.infected), Scopes: keysOf(st.scopes), Startup: startup,
		Reads: reads, Modules: e.binModules(ip), Partial: dr.partial, Children: dr.children || dr.again || dr.unlogged,
		// Of the tests that did not run again too (one that has Kids makes
		// them all run).
		Kids: slices.ContainsFunc(d.tests, func(t *TestState) bool { ts := e.next.Tests[testID(ip, t.Name)]; return ts != nil && ts.Kids })}
	switch {
	case dr.replaced:
		e.result.Warnings = append(e.result.Warnings, fmt.Sprintf("%s: the test binary's process was taken over by another program (syscall.Exec, of the binary itself or of another): what the program before it reached and read is not known, so every test of the package runs for every mutant its binary links, and the package's verdicts are not reused", ip))
	case dr.partial:
		e.result.Warnings = append(e.result.Warnings, fmt.Sprintf("%s: TestMain ended neither by returning nor by an os.Exit of the test files: what its code after m.Run() reached is not known, and the package's verdicts are not reused", ip))
	}
	for k, c := range dr.counts {
		if c > e.hits[k] {
			e.hits[k] = c
		}
	}
}

// subtests returns the first-level subtests of test n that the runtime saw
// and what n reached outside them (in one whose function is in no test file
// too), or nothing when n has fewer than two.
func subtests(n string, dr *dryResult) ([]SubTest, []string) {
	prefix := n + "/"
	var subs []SubTest
	for _, name := range dr.order {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok || rest == "" || strings.Contains(rest, "/") {
			continue
		}
		dt := dr.tests[name]
		subs = append(subs, SubTest{Name: rest, Duration: dr.subDurs[name], Reached: keysOf(dt.reached), Infected: keysOf(dt.infected)})
	}
	if len(subs) < 2 {
		return nil, nil
	}
	var body []string
	if dt := dr.tests[prefix]; dt != nil {
		body = keysOf(dt.reached)
	}
	return subs, body
}
