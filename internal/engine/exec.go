package engine

import (
	"context"
	"fmt"
	"maps"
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

func inScope(m *instrument.Mutant, changes *gitdiff.Changes, only map[string]bool) bool {
	if only != nil {
		return only[m.Key]
	}
	if changes != nil {
		return changes.Touches(m.File, m.Line, m.EndLine)
	}
	return true
}

func (e *engine) reusable(old *MutantState, scopeHash string, cands []string) bool {
	if old == nil || old.ScopeHash != scopeHash {
		return false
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
		if old.Reason != "" || old.Status != Survived && len(cands) != len(old.Covering) {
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
		seen := map[string]bool{}
		for _, f := range b.Files {
			if d := path.Dir(f); !seen[d] {
				seen[d] = true
				binDirs[ip] = append(binDirs[ip], d, decl[d])
			}
		}
		binDirs[ip] = append(binDirs[ip], "modules "+b.Modules, "reads "+readsHash(b.Reads))
		sort.Strings(binDirs[ip])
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
		if _, ok := e.accepted[m.Key]; ok || m.CompileError || !inScope(&m, changes, nil) {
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
		if !e.reusable(st, e.scopeHash[m.Scope], cands) {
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
	var jobs []*job
	for _, m := range e.allMutants() {
		k := m.Key
		sh := e.scopeHash[m.Scope]
		if m.CompileError {
			e.next.Mutants[k] = &MutantState{Status: CompileError, ScopeHash: sh}
			continue
		}
		in := inScope(&m, changes, only)
		old := e.snap.Mutants[k]
		if _, ok := e.accepted[k]; ok && !only[k] {
			// Accepted as equivalent: not run, like a mutant out of scope.
			if old != nil && old.Status != NoCoverage && old.Reason != ReasonNotInfected {
				e.next.Mutants[k] = old
			}
			continue
		}
		reached, infected := cov.reached[k], cov.infected[k]
		cands := reached
		if m.Weak {
			cands = infected
		}
		switch {
		case len(reached) == 0:
			e.next.Mutants[k] = &MutantState{Status: NoCoverage, ScopeHash: sh}
			e.decidedSet[k] = true
		case m.Weak && len(infected) == 0:
			e.next.Mutants[k] = &MutantState{Status: Survived, Reason: ReasonNotInfected, ScopeHash: sh, Hits: e.hits[k]}
			e.decidedSet[k] = true
		case !only[k] && e.reusable(old, sh, cands):
			c := *old
			c.Hits = e.hits[k]
			e.next.Mutants[k] = &c
			e.reusedSet[k] = true
		case !in:
			// A verdict decided from coverage only holds for the coverage it
			// was decided on, which may have changed since.
			if old != nil && old.Status != NoCoverage && old.Reason != ReasonNotInfected {
				e.next.Mutants[k] = old
			}
		default:
			j := &job{m: m, cands: cands, scopeHash: sh}
			if old != nil && old.Status == Killed && contains(cands, old.Killer) {
				j.killer = old.Killer
			}
			for _, id := range cands {
				if t := e.next.Tests[id]; t != nil {
					j.cost += t.Duration
				}
			}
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
	need := map[string]bool{}
	for _, j := range jobs {
		for _, id := range j.cands {
			need[e.next.Tests[id].Pkg] = true
		}
	}
	var missing []string
	for ip := range need {
		if e.bins[ip] == "" {
			missing = append(missing, ip)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		bins, err := e.build(ctx, missing)
		if err != nil {
			return err
		}
		maps.Copy(e.bins, bins)
		// Sites that did not compile were left out, which renumbers the
		// mutants after them in their files.
		cur := map[string]instrument.Mutant{}
		for _, m := range e.allMutants() {
			cur[m.Key] = m
		}
		for _, j := range jobs {
			if m, ok := cur[j.m.Key]; ok {
				j.m = m
			}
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
	for _, d := range e.pkgs {
		if d.shared {
			e.sharedDirs[e.rel(d.list.Dir)] = true
		}
	}
	var mu sync.Mutex
	done := 0
	counts := map[string]int{}
	lastLog := time.Now()
	queue := make(chan *job)
	var wg sync.WaitGroup
	for w := 0; w < e.cfg.Jobs; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := range queue {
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
	for _, j := range jobs {
		e.mu.Lock()
		failed := e.procErr != nil
		e.mu.Unlock()
		if ctx.Err() != nil || failed {
			break
		}
		queue <- j
	}
	close(queue)
	wg.Wait()
	if n := e.narrowed.Load(); n > 0 {
		e.logf("%d runs narrowed down to subtests", n)
	}
	if n := e.unconfirmed.Load(); n > 0 {
		e.result.Warnings = append(e.result.Warnings, fmt.Sprintf("%d failing runs passed when run again and killed nothing (flaky tests?)", n))
	}
	if e.procErr != nil {
		return e.procErr
	}
	return ctx.Err()
}

// workerEnv is the environment of a test binary run by worker w: the
// configured --worker-env variables with {worker} replaced, GOMUTATOR_WORKER,
// and the overlay in GOFLAGS, so that a command the tests build with go build
// or go run contains the mutants too.
func (e *engine) workerEnv(w int) []string {
	env := append([]string(nil), e.env...)
	flags := "-overlay=" + filepath.Join(e.cache, "overlay.json")
	for _, kv := range e.env {
		if old, ok := strings.CutPrefix(kv, "GOFLAGS="); ok && old != "" {
			flags = old + " " + flags
		}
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

// plan orders the runs of a mutant so that a likely killer runs first and an
// expensive test runs only when the cheaper ones did not kill it: the previous
// killer, the tests that killed other mutants of the same function, the fast
// tests of each binary together, then the slow tests one by one, shortest first.
func (e *engine) plan(j *job) []testRun {
	done := map[string]bool{}
	var runs []testRun
	add := func(ids []string) {
		byPkg := map[string][]string{}
		var pkgs []string
		for _, id := range ids {
			if done[id] {
				continue
			}
			done[id] = true
			t := e.next.Tests[id]
			if byPkg[t.Pkg] == nil {
				pkgs = append(pkgs, t.Pkg)
			}
			byPkg[t.Pkg] = append(byPkg[t.Pkg], t.Name)
		}
		sort.Strings(pkgs)
		for _, p := range pkgs {
			runs = append(runs, testRun{pkg: p, names: byPkg[p]})
		}
	}
	if j.killer != "" {
		add([]string{j.killer})
	}
	e.mu.Lock()
	var siblings []string
	for id := range e.scopeKillers[j.m.Scope] {
		if contains(j.cands, id) {
			siblings = append(siblings, id)
		}
	}
	e.mu.Unlock()
	sort.Strings(siblings)
	add(siblings)
	var fast, slow []string
	for _, id := range j.cands {
		if e.next.Tests[id].Duration < slowTest {
			fast = append(fast, id)
		} else {
			slow = append(slow, id)
		}
	}
	add(fast)
	sort.SliceStable(slow, func(a, b int) bool { return e.next.Tests[slow[a]].Duration < e.next.Tests[slow[b]].Duration })
	for _, id := range slow {
		add([]string{id})
	}
	return runs
}

func (e *engine) runJob(ctx context.Context, j *job, worker int, serial map[string]*sync.Mutex) *MutantState {
	st := &MutantState{ScopeHash: j.scopeHash, Covering: map[string]string{}, Hits: e.hits[j.m.Key]}
	for _, id := range j.cands {
		st.Covering[id] = e.next.Tests[id].Fingerprint
	}
	start := time.Now()
	defer func() { st.Duration = time.Since(start).Seconds() }()
	for _, r := range e.plan(j) {
		status, killer := e.runTests(ctx, j, r, worker, serial[r.pkg])
		switch status {
		case Pending:
			return nil // interrupted: no verdict
		case Killed:
			st.Status = Killed
			if killer != "" {
				st.Killer = testID(r.pkg, killer)
				e.mu.Lock()
				if e.scopeKillers[j.m.Scope] == nil {
					e.scopeKillers[j.m.Scope] = map[string]bool{}
				}
				e.scopeKillers[j.m.Scope][st.Killer] = true
				e.mu.Unlock()
			}
			return st
		case Timeout:
			st.Status = Timeout
			return st
		}
	}
	st.Status = Survived
	return st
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
			if i := strings.IndexByte(s, '#'); i >= 0 && e.sharedDirs[path.Dir(s[:i])] {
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
		r := e.runOn(ctx, worker, pkg, []string{"-test.count=1", "-test.paniconexit0", "-test.run=" + filter}, e.workerEnv(worker), 3*e.timeout(pkg, secs))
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

// runOn runs pkg's test binary for worker w. A process killed on timeout can
// leave work going on outside it, such as a database statement that runs on
// after its client is gone, and the worker's next process can trip over it
// (create what is still being created): a failure right after a kill is run
// again.
// withShort adds -test.short for --short.
func (e *engine) withShort(args []string) []string {
	if e.cfg.Short {
		return append(slices.Clip(args), "-test.short")
	}
	return args
}

func (e *engine) runOn(ctx context.Context, w int, pkg string, args, env []string, timeout time.Duration) *procResult {
	e.mu.Lock()
	if e.noTwin[pkg] {
		env = append(slices.Clip(env), "GOMUTATOR_NOTWIN=1")
	}
	e.mu.Unlock()
	args = e.withShort(args)
	run := func() *procResult { return runProcess(ctx, e.bins[pkg], args, e.pkgs[pkg].list.Dir, env, timeout) }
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
	env := append(e.workerEnv(worker),
		"GOMUTATOR_ACTIVE="+j.m.File+"#"+strconv.Itoa(j.m.Local),
		"GOMUTATOR_HITLIMIT="+strconv.FormatInt(limit, 10))
	if lock != nil && e.needsLock(pkg, names) {
		lock.Lock()
		defer lock.Unlock()
	}
	for range 2 {
		r := e.runOn(ctx, worker, pkg, args, env, timeout)
		switch {
		case r.err != nil && ctx.Err() != nil:
			return Pending, "", false
		case r.err != nil:
			// The binary did not start or could not be waited for: that says
			// nothing about the mutant, and the run stops with the error.
			e.mu.Lock()
			if e.procErr == nil {
				e.procErr = fmt.Errorf("running %s: %w", e.bins[pkg], r.err)
			}
			e.mu.Unlock()
			return Pending, "", false
		case r.timedOut:
			timeout *= 3
			continue
		case r.exit == rtsrc.HitLimitExit:
			return Timeout, "", false
		case r.exit == 0:
			e.observe(pkg, secs, r.elapsed)
			return Survived, "", false
		default:
			status, killer, own := e.confirmKill(ctx, r, pkg, args, env, timeout, worker)
			if status == Killed && killer != "" && e.twinCaused(ctx, pkg, killer, worker, timeout) {
				// The copies failed the test, not the mutant: decide again
				// without them (the lock, if any, is held).
				return e.runMutant(ctx, j, pkg, names, filter, secs, worker, nil)
			}
			return status, killer, own
		}
	}
	return Timeout, "", false
}

type twinCheck struct {
	once   sync.Once
	caused bool
}

// twinCaused reports whether test fails in pkg's binary without a mutant
// because the functions run their uninstrumented copies (twin.go): a copy is
// a frame of its own with a name of its own, which a test can see (the
// function of a log record's source, a caller a fixed number of frames up).
// The dry run has no copies, so such a test passes there and fails in every
// mutant run. The binary then runs without the copies from now on. Each test
// is tried once per run.
func (e *engine) twinCaused(ctx context.Context, pkg, test string, worker int, timeout time.Duration) bool {
	key := pkg + "\x00" + test
	e.mu.Lock()
	if e.noTwin[pkg] {
		e.mu.Unlock()
		return false
	}
	c := e.twinChecks[key]
	if c == nil {
		c = &twinCheck{}
		e.twinChecks[key] = c
	}
	e.mu.Unlock()
	c.once.Do(func() {
		args := []string{"-test.count=1", "-test.paniconexit0", "-test.run=" + runFilter([]string{test})}
		if r := e.runOn(ctx, worker, pkg, args, e.workerEnv(worker), timeout); r.err != nil || r.timedOut || r.exit == 0 {
			return
		}
		r := e.runOn(ctx, worker, pkg, args, append(e.workerEnv(worker), "GOMUTATOR_NOTWIN=1"), timeout)
		c.caused = r.err == nil && !r.timedOut && r.exit == 0
	})
	if c.caused {
		e.mu.Lock()
		e.noTwin[pkg] = true
		e.mu.Unlock()
	}
	return c.caused
}

// confirmKill decides a run of a mutant that failed. A failure can come from
// outside the mutant: a flaky test, a port or a database connection another
// worker holds, a TestMain that could not set up. So the run is repeated, and
// only a failure that happens again kills the mutant. When no test failed
// either time, the binary failed on its own; the tests then run without the
// mutant, and if they fail too, the environment broke: the run stops instead
// of killing every mutant.
func (e *engine) confirmKill(ctx context.Context, r *procResult, pkg string, args, env []string, timeout time.Duration, worker int) (status, killer string, own bool) {
	stop := func(err error) (string, string, bool) {
		e.mu.Lock()
		if e.procErr == nil {
			e.procErr = err
		}
		e.mu.Unlock()
		return Pending, "", false
	}
	again := e.runOn(ctx, worker, pkg, args, env, timeout)
	switch {
	case again.err != nil && ctx.Err() != nil:
		return Pending, "", false
	case again.err != nil:
		return stop(fmt.Errorf("running %s: %w", e.bins[pkg], again.err))
	case !again.timedOut && again.exit == 0:
		e.unconfirmed.Add(1)
		return Survived, "", false
	}
	failed := r
	if len(failed.failed) == 0 {
		failed = again
	}
	if len(failed.failed) == 0 {
		base := e.runOn(ctx, worker, pkg, args, e.workerEnv(worker), timeout)
		if ctx.Err() != nil {
			return Pending, "", false
		}
		if base.err != nil || base.timedOut || base.exit != 0 {
			return stop(fmt.Errorf("%s: %w now, outside any test (exit %d)\n%s", pkg, ErrBaseline, base.exit, base.tail()))
		}
		return Killed, "", false
	}
	return Killed, failed.failed[0], len(failed.subFailed) == 0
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
		mr := &MutantResult{Mutant: m, InScope: inScope(&m, changes, only), CoveredBy: cov.reached[m.Key]}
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
