package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Koki-Taniguchi/gomutator/internal/gitdiff"
	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

type coverage struct {
	reached, infected map[string][]string // mutant key -> test ids
	testsOf           map[string][]string // binary -> test ids
}

func (e *engine) coverageIndex() *coverage {
	c := &coverage{reached: map[string][]string{}, infected: map[string][]string{}, testsOf: map[string][]string{}}
	ids := make([]string, 0, len(e.next.Tests))
	for id := range e.next.Tests {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		t := e.next.Tests[id]
		if !e.current(t.Pkg) {
			continue // kept for a run on other packages (carryOver)
		}
		c.testsOf[t.Pkg] = append(c.testsOf[t.Pkg], id)
		for _, k := range t.Reached {
			c.reached[k] = append(c.reached[k], id)
		}
		for _, k := range t.Infected {
			c.infected[k] = append(c.infected[k], id)
		}
	}
	bins := make([]string, 0, len(e.next.Binaries))
	for b := range e.next.Binaries {
		bins = append(bins, b)
	}
	sort.Strings(bins)
	mutants := map[string]*instrument.Mutant{}
	for _, m := range e.allMutants() {
		mutants[m.Key] = &m
	}
	for _, b := range bins {
		bs := e.next.Binaries[b]
		if !e.current(b) {
			continue
		}
		for _, k := range bs.Reached {
			c.reached[k] = union(c.reached[k], e.staticTests(mutants[k], b, c.testsOf[b]))
		}
		for _, k := range bs.Infected {
			c.infected[k] = union(c.infected[k], e.staticTests(mutants[k], b, c.testsOf[b]))
		}
	}
	return c
}

// current reports whether pkg is a tested package of this run; the snapshot
// also keeps the tests of packages other runs were given (carryOver).
func (e *engine) current(pkg string) bool {
	d := e.pkgs[pkg]
	return d != nil && d.tested()
}

// carryOver keeps what the snapshot knows of the packages this run was not
// given, so that a run on them finds it again. It never takes part in this
// run's coverage (current).
func (e *engine) carryOver() {
	for ip, ps := range e.snap.Packages {
		if e.pkgs[ip] != nil || e.next.Packages[ip] != nil {
			continue
		}
		e.next.Packages[ip] = ps
		for _, f := range ps.Files {
			for _, m := range f.Mutants {
				if st := e.snap.Mutants[m.Key]; st != nil && e.next.Mutants[m.Key] == nil {
					e.next.Mutants[m.Key] = st
				}
			}
		}
	}
	for id, t := range e.snap.Tests {
		if e.pkgs[t.Pkg] == nil && e.next.Tests[id] == nil {
			e.next.Tests[id] = t
		}
	}
	for ip, b := range e.snap.Binaries {
		if e.pkgs[ip] == nil && e.next.Binaries[ip] == nil {
			e.next.Binaries[ip] = b
		}
	}
}

func union(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	seen := map[string]bool{}
	var out []string
	for _, x := range append(append([]string(nil), a...), b...) {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

func (e *engine) allMutants() []instrument.Mutant {
	var out []instrument.Mutant
	for _, ip := range e.order {
		for _, f := range e.pkgs[ip].files {
			out = append(out, f.Mutants...)
		}
	}
	return out
}

func (e *engine) resolveOnly() (map[string]bool, error) {
	if len(e.cfg.Only) == 0 {
		return nil, nil
	}
	all := e.allMutants()
	only := map[string]bool{}
	for _, id := range e.cfg.Only {
		var match []string
		for _, m := range all {
			if strings.HasPrefix(m.Key, id) {
				match = append(match, m.Key)
			}
		}
		switch len(match) {
		case 0:
			return nil, fmt.Errorf("--only %s: no such mutant", id)
		case 1:
			only[match[0]] = true
		default:
			return nil, fmt.Errorf("--only %s: ambiguous (%d mutants)", id, len(match))
		}
	}
	return only, nil
}

func (e *engine) inScope(m *instrument.Mutant, changes *gitdiff.Changes, only map[string]bool) bool {
	if only != nil {
		return only[m.Key]
	}
	if !inShard(m.Key, e.cfg.Shard, e.cfg.Shards) {
		return false
	}
	if changes != nil {
		return changes.Touches(m.File, m.Line, m.EndLine)
	}
	return true
}

// inShard reports whether the mutant with key falls in shard k of n (k from
// 1): every mutant does without shards.
func inShard(key string, k, n int) bool {
	if n <= 1 {
		return true
	}
	v, _ := strconv.ParseUint(key[:min(len(key), 8)], 16, 32)
	return int(v%uint64(n)) == k-1
}

func (e *engine) reusable(old *MutantState, scopeHash string, cands []string) bool {
	if old == nil || old.ScopeHash != scopeHash {
		return false
	}
	if old.Blind || e.readsChanged(old.Reads) {
		return false
	}
	for s, h := range old.Entered {
		if e.scopeHash[s] != h {
			return false
		}
	}
	if old.Whole {
		// All the binary's tests decided it: they are the same, and no
		// other.
		pkgs := map[string]bool{}
		for id, h := range old.Covering {
			t := e.next.Tests[id]
			if t == nil || t.Fingerprint != h {
				return false
			}
			pkgs[t.Pkg] = true
		}
		for id, t := range e.next.Tests {
			if _, ok := old.Covering[id]; pkgs[t.Pkg] && !ok {
				return false
			}
		}
	}
	for _, id := range cands {
		if t := e.next.Tests[id]; t != nil {
			if b := e.next.Binaries[t.Pkg]; b != nil && b.Partial {
				return false // what the end of TestMain ran is not known
			}
		}
	}
	switch {
	case old.Status == Killed && old.Killer != "":
		k := old.Killer
		if !contains(cands, k) {
			return false
		}
		t := e.next.Tests[k]
		return t != nil && t.Fingerprint == old.Covering[k]
	case old.Status == Killed, old.Status == Survived, old.Status == Timeout:
		// A survivor holds while its tests are among the unchanged tests it
		// survived: fewer tests kill no more. A kill without a failing test
		// (a crash outside any test) and a timeout need the same tests.
		if old.Reason == ReasonNotInfected || old.Status != Survived && len(cands) != len(old.Covering) {
			return false
		}
		for _, id := range cands {
			h, ok := old.Covering[id]
			t := e.next.Tests[id]
			if !ok || t == nil || t.Fingerprint != h {
				return false
			}
		}
		return true
	}
	return false
}

// fingerprint computes every test's fingerprint from the functions it ran.
func (e *engine) fingerprint() {
	decl := map[string]string{}
	for _, ps := range e.next.Packages {
		for _, f := range ps.Files {
			decl[path.Dir(f.Rel)] = ps.DeclHash
		}
	}
	binDirs := map[string][]string{}
	for ip, b := range e.next.Binaries {
		dirs := map[string]bool{}
		for _, f := range b.Files {
			dirs[path.Dir(f)] = true
		}
		binDirs[ip] = []string{"modules " + b.Modules, "reads " + readsHash(b.Reads)}
		for _, d := range slices.Sorted(maps.Keys(dirs)) {
			binDirs[ip] = append(binDirs[ip], d, decl[d])
		}
	}
	for _, t := range e.next.Tests {
		if !e.current(t.Pkg) {
			continue
		}
		parts := []string{t.Hash}
		scopes := t.Scopes
		if b := e.next.Binaries[t.Pkg]; b != nil {
			scopes = append(slices.Clone(scopes), b.Scopes...) // what initialization ran
		}
		for _, s := range scopes {
			parts = append(parts, s, e.scopeHash[s])
		}
		t.Fingerprint = hashStrings(append(parts, binDirs[t.Pkg]...)...)
	}
}

// cachedVerdicts reports whether every mutant in scope has a verdict that
// still holds.
func (e *engine) cachedVerdicts(changes *gitdiff.Changes) bool {
	e.fingerprint()
	cov := e.coverageIndex()
	for _, m := range e.allMutants() {
		if _, ok := e.accepted[m.Key]; ok || m.CompileError || !e.inScope(&m, changes, nil) {
			continue
		}
		st := e.next.Mutants[m.Key]
		if st == nil {
			return false
		}
		if st.Status == NoCoverage || (st.Status == Survived && st.Reason == ReasonNotInfected) {
			continue
		}
		cands := cov.reached[m.Key]
		if m.Weak {
			cands = cov.infected[m.Key]
		}
		// No test now reaches a mutant its verdict says one did.
		if len(cands) == 0 || !e.reusable(st, e.scopeHash[m.Scope], cands) {
			return false
		}
	}
	return true
}

func contains(xs []string, x string) bool {
	return slices.Contains(xs, x)
}

type job struct {
	m         instrument.Mutant
	cands     []string
	killer    string
	scopeHash string
	cost      float64
	entered   map[string]bool     // scope keys the mutant runs entered
	blind     bool                // a run did not record all it entered or read
	reads     map[string]bool     // what the mutant runs read (testLogReads)
	whole     map[string]struct{} // binaries whose tests all ran (runMutant)
	reason    string              // of a timeout
}

// execute decides every mutant: from coverage, from the cache, or by running it.
func (e *engine) execute(ctx context.Context, changes *gitdiff.Changes) error {
	only, err := e.resolveOnly()
	if err != nil {
		return err
	}
	e.fingerprint()
	cov := e.coverageIndex()
	e.scopeKillers = map[string]map[string]bool{}
	for _, m := range e.allMutants() {
		if old := e.snap.Mutants[m.Key]; old != nil && old.Status == Killed && old.Killer != "" {
			if e.scopeKillers[m.Scope] == nil {
				e.scopeKillers[m.Scope] = map[string]bool{}
			}
			e.scopeKillers[m.Scope][old.Killer] = true
		}
	}
	e.reusedSet = map[string]bool{}
	e.ranSet = map[string]bool{}
	e.decidedSet = map[string]bool{}
	partial := e.partialTests()
	var jobs []*job
	for _, m := range e.allMutants() {
		k := m.Key
		_, accepted := e.accepted[k]
		sh := e.scopeHash[m.Scope]
		f := mutantFacts{
			inScope: e.inScope(&m, changes, only), only: only[k], accepted: accepted, old: e.snap.Mutants[k],
			reached: cov.reached[k], infected: cov.infected[k], partial: partial[m.File], scopeHash: sh, hits: e.hits[k],
			reusable: func(old *MutantState, cands []string) bool { return e.reusable(old, sh, cands) },
		}
		if f.only {
			f.linking = e.linkingTests(m.File, f.reached)
		}
		st, act, j := classify(m, f, e.next.Tests)
		if st != nil {
			e.next.Mutants[k] = st
		}
		switch act {
		case decided:
			e.decidedSet[k] = true
		case reused:
			e.reusedSet[k] = true
		case toRun:
			jobs = append(jobs, j)
		}
	}
	if len(jobs) > 0 {
		if err := e.runJobs(ctx, jobs); err != nil {
			return err
		}
	}
	e.collectResults(changes, only)
	return nil
}

func (e *engine) runJobs(ctx context.Context, jobs []*job) error {
	start := time.Now()
	defer func() { e.result.Timing.Mutants = time.Since(start) }()
	need := map[string]struct{}{} // the binaries of the jobs' tests
	for _, j := range jobs {
		for _, id := range j.cands {
			need[e.next.Tests[id].Pkg] = struct{}{}
		}
	}
	// Those the dry run did not build (it ran none of their tests) are
	// built now. Sites that did not compile were then left out, which
	// renumbers the mutants after them in their files.
	var missing []string
	for _, ip := range slices.Sorted(maps.Keys(need)) {
		if e.bins[ip] == "" {
			missing = append(missing, ip)
		}
	}
	bins, err := e.build(ctx, missing)
	if err != nil {
		return err
	}
	maps.Copy(e.bins, bins)
	cur := map[string]instrument.Mutant{}
	for _, m := range e.allMutants() {
		cur[m.Key] = m
	}
	for _, j := range jobs {
		if m, ok := cur[j.m.Key]; ok {
			j.m = m
		}
	}
	sort.SliceStable(jobs, func(a, b int) bool { return jobs[a].cost < jobs[b].cost })
	e.logf("running %d mutants (-j %d)", len(jobs), e.cfg.Jobs)
	serial := map[string]*sync.Mutex{}
	for ip := range need {
		serial[ip] = &sync.Mutex{}
		for _, p := range e.cfg.Serial {
			if matchPkg(p, ip, e.modPath) {
				e.serialAll[ip] = true
			}
		}
	}
	e.sharedDirs = map[string]bool{}
	e.baselines = map[string]*baselineRun{}
	e.twinChecks, e.noTwin = map[string]*twinCheck{}, map[string]bool{}
	e.killed = make([]bool, e.cfg.Jobs)
	if err := os.MkdirAll(filepath.Join(e.cache, "entered"), 0o755); err != nil {
		return err
	}
	for _, d := range e.pkgs {
		if d.shared {
			e.sharedDirs[e.rel(d.list.Dir)] = true
		}
	}
	var mu sync.Mutex
	done := 0
	counts := map[string]int{}
	lastLog := time.Now()
	pending := slices.Clone(jobs)
	// take returns the next job, or nil to stop: the cheapest whose
	// --serial binaries are free now, among the next few, so that a worker
	// does not wait on a lock while others could run; else the cheapest.
	take := func() *job {
		e.mu.Lock()
		failed := e.procErr != nil
		e.mu.Unlock()
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil || failed || len(pending) == 0 {
			return nil
		}
		pick := 0
		for i, j := range pending[:min(len(pending), 4*e.cfg.Jobs)] {
			if e.locksFree(j, serial) {
				pick = i
				break
			}
		}
		j := pending[pick]
		copy(pending[1:pick+1], pending[:pick]) // in order, moving the window only
		pending = pending[1:]
		return j
	}
	var wg sync.WaitGroup
	for w := 0; w < e.cfg.Jobs; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := take(); j != nil; j = take() {
				var st *MutantState
				if j.m.CompileError {
					st = &MutantState{Status: CompileError, ScopeHash: j.scopeHash}
				} else {
					st = e.runJob(ctx, j, worker, serial)
				}
				if st == nil {
					continue
				}
				mu.Lock()
				e.next.Mutants[j.m.Key] = st
				e.ranSet[j.m.Key] = true
				done++
				counts[st.Status]++
				if time.Since(lastLog) > 5*time.Second || done == len(jobs) {
					lastLog = time.Now()
					e.logf("mutants %d/%d (killed %d, survived %d, timeout %d) %s", done, len(jobs), counts[Killed], counts[Survived], counts[Timeout], time.Since(start).Round(time.Second))
				}
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	if n := e.narrowed.Load(); n > 0 {
		e.logf("%d runs narrowed down to subtests", n)
	}
	if n := e.unconfirmed.Load(); n > 0 {
		warn := fmt.Sprintf("%d failing runs passed when run again and killed nothing (flaky tests?)", n)
		if len(e.flaky) > 0 {
			warn += ": " + strings.Join(slices.Sorted(maps.Keys(e.flaky)), ", ")
		}
		e.result.Warnings = append(e.result.Warnings, warn)
	}
	if e.procErr != nil {
		return e.procErr
	}
	return ctx.Err()
}

// workerEnv is the environment of a test binary run by worker w: the
// configured --worker-env variables with {worker} replaced, GOMUTATOR_WORKER,
// and the overlay in GOFLAGS, so that a command the tests build with go build
// or go run contains the mutants too. GOFLAGS keeps what go env has (the
// environment's, or go's configuration file's, which the variable hides).
func (e *engine) workerEnv(w int) []string {
	env := append([]string(nil), e.env...)
	flags := "-overlay=" + filepath.Join(e.cache, "overlay.json")
	if e.goFlags != "" {
		flags = e.goFlags + " " + flags
	}
	env = append(env, "GOFLAGS="+flags)
	n := strconv.Itoa(w)
	for _, kv := range e.cfg.WorkerEnv {
		env = append(env, strings.ReplaceAll(kv, "{worker}", n))
	}
	return append(env, "GOMUTATOR_WORKER="+n)
}

// matchPkg matches an import path against "all", "./rel/...", "path/...", or a glob.
func matchPkg(pattern, ip, mod string) bool {
	if pattern == "all" {
		return true
	}
	if strings.HasPrefix(pattern, "./") || pattern == "." {
		pattern = strings.TrimSuffix(mod+"/"+strings.TrimPrefix(strings.TrimPrefix(pattern, "."), "/"), "/")
	}
	if base, ok := strings.CutSuffix(pattern, "/..."); ok {
		return ip == base || strings.HasPrefix(ip, base+"/")
	}
	ok, _ := path.Match(pattern, ip)
	return ok || pattern == ip
}

// slowTest is the dry-run duration from which a test runs in a process of
// its own, after the cheaper tests had their chance to kill the mutant. A
// variable so that tests of the engine need not be that slow.
var slowTest = 1.0

type testRun struct {
	pkg   string
	names []string
}

// plan orders the runs of mutant j's tests (planRuns), with the tests that
// killed other mutants of the same function in this run.
func (e *engine) plan(j *job) []testRun {
	e.mu.Lock()
	var siblings []string
	for id := range e.scopeKillers[j.m.Scope] {
		if contains(j.cands, id) {
			siblings = append(siblings, id)
		}
	}
	e.mu.Unlock()
	sort.Strings(siblings)
	return planRuns(j.cands, j.killer, siblings, e.next.Tests, e.next.Binaries)
}

// planRuns orders the runs of a mutant's tests cands so that a likely killer
// runs first and an expensive test runs only when the cheaper ones did not
// kill it: the previous killer, the siblings (tests that killed other
// mutants of the same function), then the others in batches that double
// (doubling). The tests of one binary in a step run together in one process,
// the cheapest binary first: a process runs its tests in the order of the
// source, so a unit test that kills the mutant at once must not wait behind
// slower tests, of its own binary or of another.
func planRuns(cands []string, killer string, siblings []string, tests map[string]*TestState, bins map[string]*BinaryState) []testRun {
	done := map[string]bool{}
	var runs []testRun
	add := func(ids []string) {
		byPkg := map[string][]string{}
		cost := map[string]float64{}
		var pkgs []string
		for _, id := range ids {
			if done[id] {
				continue
			}
			done[id] = true
			t := tests[id]
			if byPkg[t.Pkg] == nil {
				pkgs = append(pkgs, t.Pkg)
			}
			byPkg[t.Pkg] = append(byPkg[t.Pkg], t.Name)
			cost[t.Pkg] += t.Duration
		}
		sort.Slice(pkgs, func(a, b int) bool {
			if cost[pkgs[a]] != cost[pkgs[b]] {
				return cost[pkgs[a]] < cost[pkgs[b]]
			}
			return pkgs[a] < pkgs[b]
		})
		for _, p := range pkgs {
			runs = append(runs, testRun{pkg: p, names: byPkg[p]})
		}
	}
	if killer != "" {
		add([]string{killer})
	}
	add(siblings)
	var rest []string
	for _, id := range cands {
		if !done[id] {
			rest = append(rest, id)
		}
	}
	for _, batch := range doubling(rest, tests, bins) {
		add(batch)
	}
	return runs
}

// processStart is what starting a test binary costs at least, when the dry
// run measured less.
const processStart = 0.05

// doubling splits tests into batches that double, cheapest first: a batch
// takes the next tests while their dry-run time stays within what the
// batches before it cost together (their tests and their processes'
// startup), or within the startup of a process, whichever is more. A kill by
// a cheap test then comes after little work, a survivor starts a process per
// doubling rather than per test, and tests that cost less than a process's
// startup (unit tests, or any behind a TestMain that sets a database up) run
// together.
func doubling(ids []string, tests map[string]*TestState, bins map[string]*BinaryState) [][]string {
	ids = slices.Clone(ids)
	sort.SliceStable(ids, func(a, b int) bool { return tests[ids[a]].Duration < tests[ids[b]].Duration })
	startup := func(id string) float64 {
		if b := bins[tests[id].Pkg]; b != nil {
			return max(b.Startup, processStart)
		}
		return processStart
	}
	var out [][]string
	spent := 0.0
	for i := 0; i < len(ids); {
		limit := max(spent, startup(ids[i]))
		var batch []string
		secs := 0.0
		started := map[string]bool{}
		for i < len(ids) && (len(batch) == 0 || secs+tests[ids[i]].Duration <= limit) {
			if p := tests[ids[i]].Pkg; !started[p] {
				started[p] = true
				spent += startup(ids[i])
			}
			secs += tests[ids[i]].Duration
			batch = append(batch, ids[i])
			i++
		}
		spent += secs
		out = append(out, batch)
	}
	return out
}

func (e *engine) runJob(ctx context.Context, j *job, worker int, serial map[string]*sync.Mutex) *MutantState {
	st := &MutantState{ScopeHash: j.scopeHash, Covering: map[string]string{}, Hits: e.hits[j.m.Key]}
	for _, id := range j.cands {
		st.Covering[id] = e.next.Tests[id].Fingerprint
	}
	start := time.Now()
	j.entered, j.reads, j.whole = map[string]bool{}, map[string]bool{}, map[string]struct{}{}
	defer func() {
		st.Duration = time.Since(start).Seconds()
		for pkg := range j.whole {
			// The verdict holds while all the binary's tests are the same.
			st.Whole = true
			for _, t := range e.next.Tests {
				if t.Pkg == pkg {
					st.Covering[testID(pkg, t.Name)] = t.Fingerprint
				}
			}
		}
		st.Entered = e.beyond(j.entered, st, e.scopesOf, func(s string) string { return e.scopeHash[s] })
		st.Blind = j.blind
		st.Reads = e.beyond(j.reads, st, e.readsOf, e.readHash)
	}()
	for _, r := range e.plan(j) {
		status, killer := e.runTests(ctx, j, r, worker, serial[r.pkg])
		switch status {
		case Pending:
			return nil // interrupted: no verdict
		case Killed:
			st.Status = Killed
			if killer != "" {
				st.Killer = testID(r.pkg, killer)
				// Only the killer's fingerprint decides the kill's reuse.
				st.Covering = map[string]string{st.Killer: e.next.Tests[st.Killer].Fingerprint}
				e.mu.Lock()
				if e.scopeKillers[j.m.Scope] == nil {
					e.scopeKillers[j.m.Scope] = map[string]bool{}
				}
				e.scopeKillers[j.m.Scope][st.Killer] = true
				e.mu.Unlock()
			}
			return st
		case Timeout:
			st.Status, st.Reason = Timeout, j.reason
			return st
		}
	}
	st.Status = Survived
	return st
}

// locksFree reports whether none of the --serial locks job j's tests take is
// held now (a hint for the order of the jobs: it may be taken right after).
func (e *engine) locksFree(j *job, serial map[string]*sync.Mutex) bool {
	byPkg := map[string][]string{}
	for _, id := range j.cands {
		t := e.next.Tests[id]
		byPkg[t.Pkg] = append(byPkg[t.Pkg], t.Name)
	}
	for pkg, names := range byPkg {
		if l := serial[pkg]; l != nil && e.needsLock(pkg, names) {
			if !l.TryLock() {
				return false
			}
			l.Unlock()
		}
	}
	return true
}

// needsLock reports whether running tests names of pkg must not overlap
// another mutant's run of the same binary.
func (e *engine) needsLock(pkg string, names []string) bool {
	if e.serialAll[pkg] {
		return true
	}
	if len(e.sharedDirs) == 0 {
		return false
	}
	for _, n := range names {
		t := e.next.Tests[testID(pkg, n)]
		if t == nil {
			continue
		}
		for _, s := range t.Scopes {
			if file, _, _ := strings.Cut(s, "#"); e.sharedDirs[path.Dir(file)] {
				return true
			}
		}
	}
	return false
}

// runTests runs the tests of r with mutant j active. A slow test alone is
// first narrowed down to the subtests that reach the mutant, provided that
// they take at most half the test's time and pass on their own without it,
// for a cheap chance to kill it. A subtest that does not reach the mutant can
// still observe it through what an earlier one left behind, so only the whole
// test tells that the mutant survives; the whole test also decides a failure
// of the narrowed test that none of its subtests reports (the test's own code
// failed, perhaps over what the left-out subtests would have done).
func (e *engine) runTests(ctx context.Context, j *job, r testRun, worker int, lock *sync.Mutex) (string, string) {
	seconds := 0.0
	for _, n := range r.names {
		if t := e.next.Tests[testID(r.pkg, n)]; t != nil {
			seconds += t.Duration
		}
	}
	if len(r.names) == 1 {
		t := e.next.Tests[testID(r.pkg, r.names[0])]
		for _, sel := range e.narrowings(t, &j.m) {
			filter, secs := subFilter(t, sel)
			if secs > t.Duration/2 || !e.baseline(ctx, r.pkg, r.names, filter, secs, worker, lock) {
				continue
			}
			e.narrowed.Add(1)
			status, killer, own := e.runMutant(ctx, j, r.pkg, r.names, filter, secs, worker, lock)
			if status == Survived || status == Killed && own {
				break
			}
			return status, killer
		}
	}
	status, killer, _ := e.runMutant(ctx, j, r.pkg, r.names, runFilter(r.names), seconds, worker, lock)
	return status, killer
}

// narrowings returns the subtest selections to try for mutant m in the slow
// test t, or none to run t whole: the subtests that reach m (infect it, for a
// weak mutant), then the same with the first subtest, which often prepares
// what the others use. A mutant that t's own code or the package
// initialization reaches is not narrowed: what it changes could reach any
// subtest.
func (e *engine) narrowings(t *TestState, m *instrument.Mutant) [][]string {
	if len(t.Subs) < 2 || sortedHas(t.Body, m.Key) {
		return nil
	}
	if b := e.next.Binaries[t.Pkg]; b == nil || sortedHas(b.Reached, m.Key) {
		return nil
	}
	var sel []string
	for _, s := range t.Subs {
		keys := s.Reached
		if m.Weak {
			keys = s.Infected
		}
		if sortedHas(keys, m.Key) {
			sel = append(sel, s.Name)
		}
	}
	if len(sel) == 0 || len(sel) == len(t.Subs) {
		return nil
	}
	out := [][]string{sel}
	if first := t.Subs[0].Name; sel[0] != first && len(sel)+1 < len(t.Subs) {
		out = append(out, append([]string{first}, sel...))
	}
	return out
}

func sortedHas(xs []string, x string) bool {
	i := sort.SearchStrings(xs, x)
	return i < len(xs) && xs[i] == x
}

// subFilter returns the -test.run filter that runs the subtests sel of t,
// and the dry-run seconds of that: t's own code plus the selected subtests.
func subFilter(t *TestState, sel []string) (string, float64) {
	own := t.Duration
	dur := map[string]float64{}
	for _, s := range t.Subs {
		own -= s.Duration
		dur[s.Name] = s.Duration
	}
	secs := max(own, 0)
	quoted := make([]string, len(sel))
	for i, s := range sel {
		quoted[i] = regexp.QuoteMeta(s)
		secs += dur[s]
	}
	return "^" + t.Name + "$/^(" + strings.Join(quoted, "|") + ")$", secs
}

type baselineRun struct {
	once sync.Once
	ok   bool
}

// baseline reports whether the tests filter selects pass without a mutant,
// running them once per run.
func (e *engine) baseline(ctx context.Context, pkg string, names []string, filter string, secs float64, worker int, lock *sync.Mutex) bool {
	key := pkg + "\x00" + filter
	e.mu.Lock()
	b := e.baselines[key]
	if b == nil {
		b = &baselineRun{}
		e.baselines[key] = b
	}
	e.mu.Unlock()
	b.once.Do(func() {
		if lock != nil && e.needsLock(pkg, names) {
			lock.Lock()
			defer lock.Unlock()
		}
		r := e.runOn(ctx, worker, pkg, []string{"-test.count=1", "-test.paniconexit0", "-test.run=" + filter}, e.workerEnv(worker), 3*e.timeout(pkg, secs), nil)
		b.ok = r.err == nil && !r.timedOut && r.exit == 0
		if b.ok {
			e.observe(pkg, secs, r.elapsed)
		}
	})
	return b.ok
}

// timeout is the time limit of a run whose tests took secs in the dry run:
// twice that, scaled by the slowdown seen so far, plus 5 s.
func (e *engine) timeout(pkg string, secs float64) time.Duration {
	if b := e.next.Binaries[pkg]; b != nil {
		secs += b.Startup
	}
	f := 1.0
	e.mu.Lock()
	if n := len(e.slowdowns); n > 0 {
		f = max(e.slowdowns[n*9/10], 1)
	}
	e.mu.Unlock()
	return time.Duration((2*f*secs + 5) * float64(time.Second))
}

// observe records how much slower than in the dry run a passing run of tests
// that took secs there was. The dry run runs one binary at a time and the
// mutants -j at a time, so tests that wait on a shared service (a database)
// or a busy CPU take several times longer; time limits scale by the 90th
// percentile of the slowdowns seen, which a few mutants that slow their tests
// down do not move. Runs under a second say more about process start than
// about the tests, and are left out.
func (e *engine) observe(pkg string, secs float64, elapsed time.Duration) {
	if b := e.next.Binaries[pkg]; b != nil {
		secs += b.Startup
	}
	if secs < slowTest {
		return
	}
	f := elapsed.Seconds() / secs
	e.mu.Lock()
	i := sort.SearchFloat64s(e.slowdowns, f)
	e.slowdowns = slices.Insert(e.slowdowns, i, f)
	e.mu.Unlock()
}

// testFlags adds -test.short for --short and -test.cpu for --test-cpu: the
// dry run and the mutant runs run the tests alike.
func (e *engine) testFlags(args []string) []string {
	args = slices.Clip(args)
	if e.cfg.Short {
		args = append(args, "-test.short")
	}
	if e.cfg.TestCPU > 0 {
		args = append(args, "-test.cpu="+strconv.Itoa(e.cfg.TestCPU))
	}
	return args
}

// runOn runs pkg's test binary for worker w. A process killed on timeout can
// leave work going on outside it, such as a database statement that runs on
// after its client is gone, and the worker's next process can trip over it
// (create what is still being created): a failure right after a kill is run
// again.
func (e *engine) runOn(ctx context.Context, w int, pkg string, args, env []string, timeout time.Duration, before func()) *procResult {
	e.mu.Lock()
	if e.noTwin[pkg] {
		env = append(slices.Clip(env), "GOMUTATOR_NOTWIN=1")
	}
	e.mu.Unlock()
	args = e.testFlags(args)
	run := func() *procResult {
		if before != nil {
			before() // for each process: what one left is not the next one's
		}
		e.processes.Add(1)
		return e.runBin(ctx, e.bins[pkg], args, e.pkgs[pkg].list.Dir, env, timeout)
	}
	r := run()
	if e.killed[w] && !r.timedOut && r.exit != 0 && ctx.Err() == nil {
		r = run()
	}
	e.killed[w] = r.timedOut
	return r
}

// runMutant runs the tests filter selects in pkg's binary with mutant j
// active; names are the top-level tests among them and secs their dry-run
// time. own reports a failure that no subtest reported.
func (e *engine) runMutant(ctx context.Context, j *job, pkg string, names []string, filter string, secs float64, worker int, lock *sync.Mutex) (status, killer string, own bool) {
	timeout := e.timeout(pkg, secs)
	limit := max(e.hits[j.m.Key]*100, 1_000_000)
	args := []string{"-test.count=1", "-test.paniconexit0", "-test.failfast", "-test.run=" + filter}
	entered := filepath.Join(e.cache, "entered", strconv.Itoa(worker))
	testLog := entered + ".log"
	env := append(e.workerEnv(worker),
		"GOMUTATOR_ACTIVE="+j.m.File+"#"+strconv.Itoa(j.m.Local),
		"GOMUTATOR_HITLIMIT="+strconv.FormatInt(limit, 10),
		"GOMUTATOR_ENTERED="+entered)
	held := lock != nil && e.needsLock(pkg, names)
	if held {
		lock.Lock()
		defer lock.Unlock()
	}
	// The runs stop at the first failure (-test.failfast), which go test
	// does not: where TestMain exits 0 though m.Run() failed, or where it
	// is not known that m.Run() returned 0 once (Unseen), a test after a
	// failure can still end the binary (a panic, an exit), and the runs from
	// then on go through all the tests.
	failfast := true
	// mutantRun runs the tests with the mutant active (and extra in the
	// environment), adds what the run entered and read to the job's, and
	// returns it with its records; cleared reports that it found no file of
	// an earlier run, logged that its test log is whole.
	mutantRun := func(timeout time.Duration, extra ...string) (r *procResult, rec record, cleared, logged bool) {
		runArgs := slices.Clip(args)
		if !failfast {
			runArgs = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "-test.failfast" })
		}
		// The runtime creates the one as it starts, testing the other as
		// m.Run() does: what is there from an earlier run, or process, must
		// not pass for this one's.
		r = e.runOn(ctx, worker, pkg, append(runArgs, "-test.testlogfile="+testLog), append(slices.Clip(env), extra...), timeout, func() {
			cleared = removeStale(entered) && removeStale(testLog)
		})
		r.selectedOnly(names)
		reads, logged := e.testLogReads(testLog, e.pkgs[pkg].list.Dir, worker)
		maps.Copy(j.reads, reads)
		return r, e.readEntered(entered, j.entered), cleared, logged
	}
	var died []string // the tests whose panic ended a run
	run := func(mutant bool, timeout time.Duration) *procResult {
		if !mutant {
			r := e.runOn(ctx, worker, pkg, args, e.workerEnv(worker), timeout, nil)
			r.selectedOnly(names)
			return r
		}
		r, rec, cleared, logged := mutantRun(timeout)
		if failfast && !r.timedOut && r.exit == 0 && (rec.returns != 1 || rec.ran != 0) {
			failfast = false // TestMain may have hidden a failure
			r, rec, cleared, logged = mutantRun(timeout)
		}
		// The testing package writes the test log out as m.Run() returns: a
		// run that ended before (killed, a panic or an exit in a test) may
		// have read what the log does not hold, and so may TestMain's code
		// after it, if it decided the exit code (a leak check, a file).
		switch p := rec.diedAt(); {
		case cleared && logged && rec.complete() && r.exit == rec.ran:
			r.fromRecords(rec.fails)
		case cleared && p != "" && !r.timedOut && r.exit != 0:
			// go test ended at p's panic: p failed, and its parents. If the
			// mutant is killed, a run that recovers the panic holds what
			// this one read (below).
			failed := append(rec.fails, p)
			if top, _, sub := strings.Cut(p, "/"); sub {
				failed = append(failed, top)
			}
			r.fromRecords(failed)
			died = append(died, p)
		default:
			j.blind = true
		}
		return r
	}
	e.mu.Lock()
	twinsOff := e.noTwin[pkg] // so are the runs that follow
	e.mu.Unlock()
	v := decideRuns(run, timeout, func() bool { return ctx.Err() != nil }, e.bins[pkg], pkg)
	j.reason = v.reason
	if len(died) > 0 && (v.status != Killed || !e.recordPanic(mutantRun, died, v.timeout)) {
		j.blind = true
	}
	switch {
	case v.stop != nil && errors.Is(v.stop, ErrBaseline) && !twinsOff && e.twinsFailBinary(ctx, pkg, args, worker, v.timeout):
		// The copies failed the binary outside any test (its TestMain sees
		// their names), not the environment: decide again without them
		// (the lock, if any, is held).
		return e.runMutant(ctx, j, pkg, names, filter, secs, worker, nil)
	case v.stop != nil:
		e.mu.Lock()
		if e.procErr == nil {
			e.procErr = v.stop
		}
		e.mu.Unlock()
	case v.unconfirmed:
		e.unconfirmed.Add(1)
		e.mu.Lock()
		for _, name := range v.flaky {
			if e.flaky == nil {
				e.flaky = map[string]bool{}
			}
			e.flaky[testID(pkg, name)] = true
		}
		e.mu.Unlock()
	case v.passed != nil:
		e.observe(pkg, secs, v.passed.elapsed)
	case v.status == Killed && v.killer != "":
		caused, alone := e.twinCaused(ctx, pkg, v.killer, worker, v.timeout, twinsOff)
		if caused {
			// The copies failed the test, not the mutant: decide again
			// without them (the lock, if any, is held).
			return e.runMutant(ctx, j, pkg, names, filter, secs, worker, nil)
		}
		if !alone {
			// The test passes on its own; with the tests run before it, it
			// can still fail without the mutant (one leaves behind what it
			// trips on). They are among names: the lock, if they need it,
			// is held.
			before, secs := e.testsUpTo(pkg, names, v.killer)
			alone = len(before) > 1 && !e.baseline(ctx, pkg, before, runFilter(before), secs, worker, nil)
		}
		if !alone {
			break
		}
		if all, allSecs := e.binaryTests(pkg); filter != runFilter(all) {
			// The test fails on its own without the mutant: leaving out the
			// tests that do not reach the mutant broke it (one prepares
			// what it uses). All the binary's tests, which passed the dry
			// run, decide; the lock is taken for them unless it is held.
			if held {
				lock = nil
			}
			j.whole[pkg] = struct{}{}
			return e.runMutant(ctx, j, pkg, all, runFilter(all), allSecs, worker, lock)
		}
	}
	return v.status, v.killer, v.own
}

// recordPanic runs a killed mutant's tests once more, recovering the tests'
// panics (GOMUTATOR_RECOVER), for what the runs that ended at a panic (died)
// read: testing writes the test log out as m.Run() returns. Up to the
// panic, the run is theirs (it recovered none before it: the first it
// recovered is theirs, which all of them ended at); after it, a superset,
// which goes on to m.Run()'s return (Recover). It reports whether the
// records of that run hold what they read: whole, and m.Run()'s code the
// exit code.
func (e *engine) recordPanic(mutantRun func(time.Duration, ...string) (*procResult, record, bool, bool), died []string, timeout time.Duration) bool {
	p := died[0]
	if slices.ContainsFunc(died, func(d string) bool { return d != p }) {
		return false
	}
	r, rec, cleared, logged := mutantRun(timeout, "GOMUTATOR_RECOVER=1")
	return cleared && logged && rec.complete() && !r.timedOut && r.exit == rec.ran &&
		len(rec.recovered) > 0 && rec.recovered[0] == p
}

// testsUpTo returns, with their dry-run seconds, the tests among names that
// go test runs before test, and test: the tests, then the fuzz targets'
// seeds, then the examples, each in the order of the source.
func (e *engine) testsUpTo(pkg string, names []string, test string) ([]string, float64) {
	pos := map[string]int{}
	for i, t := range e.pkgs[pkg].tests {
		pos[t.Name] = i
		switch {
		case strings.HasPrefix(t.Name, "Fuzz"):
			pos[t.Name] += len(e.pkgs[pkg].tests)
		case strings.HasPrefix(t.Name, "Example"):
			pos[t.Name] += 2 * len(e.pkgs[pkg].tests)
		}
	}
	var out []string
	secs := 0.0
	for _, n := range names {
		if pos[n] <= pos[test] {
			out = append(out, n)
			if t := e.next.Tests[testID(pkg, n)]; t != nil {
				secs += t.Duration
			}
		}
	}
	return out, secs
}

// removeStale removes path and reports whether it is gone: a file that
// stays (its directory does not let it go) is the last run's, not this one's.
func removeStale(path string) bool {
	err := os.Remove(path)
	return err == nil || errors.Is(err, fs.ErrNotExist)
}

// record is what a mutant run wrote to GOMUTATOR_ENTERED besides the
// scopes it entered (see rt.go).
type record struct {
	ran       int      // the code m.Run() returned, the last RanMark
	returns   int      // how many times m.Run() returned
	child     bool     // a process the tests started wrote there (ChildMark)
	whole     bool     // EndMark is the last line, ending with its line break, and counts the lines before it
	fails     []string // the tests that failed (FailMark)
	panics    []string // the tests a panic left (PanicMark)
	aborts    []string // the tests a cleanup skipped after that (AbortMark)
	recovered []string // the tests whose panic the run recovered (RecoveredMark)
}

// complete reports whether what the run read is all in its test log: m.Run()
// returned once (not a panic, a kill, an os.Exit in a test; nor a second
// call, whose reads the log holds with the first's), no process the tests
// started wrote there, and the records are whole (a write that failed, or
// was cut short, leaves them not).
func (r record) complete() bool { return r.returns == 1 && !r.child && r.whole }

// diedAt returns the test whose panic ended the run (go test ends at it,
// before m.Run() returns): one panic left a test, no cleanup skipped it, and
// m.Run() did not return; or "".
func (r record) diedAt() string {
	if len(r.panics) != 1 || len(r.aborts) != 0 || r.returns != 0 || r.child {
		return ""
	}
	return r.panics[0]
}

// readEntered adds to entered the scopes a mutant run wrote to path (see
// GOMUTATOR_ENTERED in rt.go), and returns the rest of what it wrote: none
// where it wrote no file (the process did not start the runtime, or could
// not write it). A scope's line is a file key, which ends in .go and can
// hold spaces ("fail x.go"), and a number; a mark's, a word and what
// follows, a test's name (which has no spaces) or a number.
func (e *engine) readEntered(path string, entered map[string]bool) record {
	var rec record
	b, err := os.ReadFile(path)
	if err != nil {
		return rec
	}
	byRel := map[string][]string{}
	n := -1
	for line := range strings.Lines(string(b)) {
		n++
		rec.whole = false // the end, if any, is the last line, with its line break
		line, broken := strings.CutSuffix(line, "\n")
		if i := strings.LastIndexByte(line, ' '); i >= 0 && strings.HasSuffix(line[:i], ".go") {
			if p, err := strconv.Atoi(line[i+1:]); err == nil {
				rel := line[:i]
				scopes, ok := byRel[rel]
				if !ok {
					_, scopes = e.localKeys(rel)
					byRel[rel] = scopes
				}
				if 0 <= p && p < len(scopes) { // every probe is a scope's (enterScope)
					entered[scopes[p]] = true
				}
				continue
			}
		}
		mark, arg, _ := strings.Cut(line, " ")
		switch mark {
		case rtsrc.ChildMark:
			rec.child = true
		case rtsrc.FailMark:
			rec.fails = append(rec.fails, arg)
		case rtsrc.PanicMark:
			rec.panics = append(rec.panics, arg)
		case rtsrc.AbortMark:
			rec.aborts = append(rec.aborts, arg)
		case rtsrc.RecoveredMark:
			rec.recovered = append(rec.recovered, arg)
		case rtsrc.RanMark:
			if code, err := strconv.Atoi(arg); err == nil {
				rec.ran, rec.returns = code, rec.returns+1
			}
		case rtsrc.EndMark: // as many lines before it as the process wrote
			c, err := strconv.Atoi(arg)
			rec.whole = err == nil && broken && c == n
		}
	}
	return rec
}

// beyond returns, with their hashes (hash), what of in not every
// fingerprint st's verdict is reused by hashes (hashed: what a test's
// hashes): the killer's, or every covering test's, any of which may be all
// that is left to reuse a survivor (spec/GomutatorSpec/Entered.lean). A
// mutant can take its tests into code the original never runs (a branch it
// turns), or have them read what they did not; the verdict holds only while
// that is the same.
func (e *engine) beyond(in map[string]bool, st *MutantState, hashed func(*TestState) []string, hash func(string) string) map[string]string {
	tests := slices.Collect(maps.Keys(st.Covering))
	if st.Killer != "" {
		tests = []string{st.Killer}
	}
	by := map[string]int{} // how many of the tests hash it
	n := 0
	for _, id := range tests {
		if t := e.next.Tests[id]; t != nil {
			n++
			for _, k := range slices.Compact(slices.Sorted(slices.Values(hashed(t)))) {
				by[k]++
			}
		}
	}
	var out map[string]string
	for k := range in {
		if n == 0 || by[k] < n {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = hash(k)
		}
	}
	return out
}

// scopesOf are the functions a test's fingerprint hashes: those it ran,
// and those its binary's initialization ran.
func (e *engine) scopesOf(t *TestState) []string {
	out := slices.Clone(t.Scopes)
	if b := e.next.Binaries[t.Pkg]; b != nil {
		out = append(out, b.Scopes...)
	}
	return out
}

// readsOf is what a test's fingerprint hashes of what its binary read.
func (e *engine) readsOf(t *TestState) []string {
	if b := e.next.Binaries[t.Pkg]; b != nil {
		return slices.Collect(maps.Keys(b.Reads))
	}
	return nil
}

// linkingTests returns, sorted, the tests of this run's binaries that link
// the instrumented file rel, and the tests that reached the mutant besides
// (reached: through a command they run).
func (e *engine) linkingTests(rel string, reached []string) []string {
	out := slices.Clone(reached)
	for id, t := range e.next.Tests {
		if b := e.next.Binaries[t.Pkg]; b != nil && e.current(t.Pkg) && slices.Contains(b.Files, rel) {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// partialTests returns, by instrumented file, the tests of this run's
// binaries that link it and whose records stop at m.Run() (Partial).
func (e *engine) partialTests() map[string][]string {
	out := map[string][]string{}
	for id, t := range e.next.Tests {
		if b := e.next.Binaries[t.Pkg]; b != nil && b.Partial && e.current(t.Pkg) {
			for _, rel := range b.Files {
				out[rel] = append(out[rel], id)
			}
		}
	}
	return out
}

// binaryTests returns the top-level tests of pkg's binary and their dry-run
// seconds.
func (e *engine) binaryTests(pkg string) ([]string, float64) {
	var names []string
	secs := 0.0
	for _, t := range e.next.Tests {
		if t.Pkg == pkg {
			names = append(names, t.Name)
			secs += t.Duration
		}
	}
	sort.Strings(names)
	return names, secs
}

type twinCheck struct {
	once   sync.Once
	caused bool
	alone  bool
}

// twinCaused reports whether test fails in pkg's binary without a mutant
// because the functions run their uninstrumented copies (twin.go): a copy is
// a frame of its own with a name of its own, which a test can see (the
// function of a log record's source, a caller a fixed number of frames up).
// The dry run has no copies, so such a test passes there and fails in every
// mutant run. The binary then runs without the copies from now on. alone
// reports that the test fails on its own without the copies too. Each test
// is tried once per run.
func (e *engine) twinCaused(ctx context.Context, pkg, test string, worker int, timeout time.Duration, twinsOff bool) (caused, alone bool) {
	key := pkg + "\x00" + test
	e.mu.Lock()
	c := e.twinChecks[key]
	if c == nil {
		c = &twinCheck{}
		e.twinChecks[key] = c
	}
	e.mu.Unlock()
	c.once.Do(func() {
		args := []string{"-test.count=1", "-test.paniconexit0", "-test.run=" + runFilter([]string{test})}
		if r := e.runOn(ctx, worker, pkg, args, e.workerEnv(worker), timeout, nil); r.err != nil || r.timedOut || r.exit == 0 {
			return
		}
		r := e.runOn(ctx, worker, pkg, args, append(e.workerEnv(worker), "GOMUTATOR_NOTWIN=1"), timeout, nil)
		passed := r.err == nil && !r.timedOut && r.exit == 0
		c.caused, c.alone = passed, !passed && r.err == nil
	})
	if twinsOff { // the runs were without the copies
		return false, c.alone
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if c.caused {
		e.noTwin[pkg] = true
	}
	// The copies are off now, by this check or another one that ran while
	// the runs, made with them, did: they are made again without.
	return e.noTwin[pkg], c.alone
}

// twinsFailBinary reports whether the tests args select of pkg, which
// failed outside any test without a mutant, pass without the uninstrumented
// copies; the binary then runs without them from now on.
func (e *engine) twinsFailBinary(ctx context.Context, pkg string, args []string, worker int, timeout time.Duration) bool {
	r := e.runOn(ctx, worker, pkg, args, append(e.workerEnv(worker), "GOMUTATOR_NOTWIN=1"), timeout, nil)
	if r.err != nil || r.timedOut || r.exit != 0 {
		return false
	}
	e.mu.Lock()
	e.noTwin[pkg] = true
	e.mu.Unlock()
	return true
}

// restoreFromSnapshot sets up the packages from the cached instrumentation.
func (e *engine) restoreFromSnapshot() {
	for ip, ps := range e.snap.Packages {
		if d := e.pkgs[ip]; d != nil {
			d.files = ps.Files
		}
	}
	e.indexScopes()
}

func (e *engine) collectResults(changes *gitdiff.Changes, only map[string]bool) {
	cov := e.coverageIndex()
	present := map[string]bool{}
	for _, m := range e.allMutants() {
		present[m.Key] = true
		mr := &MutantResult{Mutant: m, InScope: e.inScope(&m, changes, only), CoveredBy: cov.reached[m.Key]}
		st := e.next.Mutants[m.Key]
		reason, accepted := e.accepted[m.Key]
		switch {
		case m.CompileError:
			mr.Status = CompileError
		case accepted && !only[m.Key]:
			mr.Status, mr.Reason = Ignored, "accepted: "+reason
		case !mr.InScope || st == nil:
			mr.Status = Pending
		default:
			mr.Status, mr.Reason, mr.Duration = st.Status, st.Reason, st.Duration
			if st.Killer != "" {
				mr.KilledBy = []string{st.Killer}
			}
		}
		if mr.InScope && mr.Status != Ignored {
			switch {
			case e.ranSet[m.Key]:
				e.result.Ran++
			case e.decidedSet[m.Key]:
				e.result.Decided++
			case e.reusedSet[m.Key] || e.ranSet == nil:
				mr.Reused = true
				e.result.Reused++
			}
		}
		e.result.Mutants = append(e.result.Mutants, mr)
	}
	var gone []string
	for k := range e.accepted {
		if !present[k] {
			gone = append(gone, k)
		}
	}
	sort.Strings(gone)
	for _, k := range gone {
		e.result.Warnings = append(e.result.Warnings, fmt.Sprintf("%s: accepted mutant %s is gone (its code changed; accept the new one again if it is still equivalent): %s", AcceptedFile, k, e.accepted[k]))
	}
	sort.SliceStable(e.result.Mutants, func(a, b int) bool {
		x, y := e.result.Mutants[a], e.result.Mutants[b]
		if x.File != y.File {
			return x.File < y.File
		}
		if x.Line != y.Line {
			return x.Line < y.Line
		}
		if x.Col != y.Col {
			return x.Col < y.Col
		}
		return x.Key < y.Key
	})
	e.result.Tests = map[string]*TestState{}
	for id, t := range e.next.Tests {
		if e.current(t.Pkg) {
			e.result.Tests[id] = t
		}
	}
	e.result.Scopes = map[string]instrument.Scope{}
	for _, f := range e.fileByRel {
		for _, sc := range f.Scopes {
			e.result.Scopes[sc.Key] = sc
		}
	}
}
