package engine

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// affectedTests returns the tests whose coverage has to be collected again:
// new or changed tests, and tests that ran a function (or a package's
// declarations) that changed since the last run.
func (e *engine) affectedTests() map[string]bool {
	affected := map[string]bool{}
	oldScope := map[string]string{}
	for _, ps := range e.snap.Packages {
		for _, f := range ps.Files {
			for _, s := range f.Scopes {
				oldScope[s.Key] = s.Hash
			}
		}
	}
	changed := map[string]bool{}
	for k, h := range oldScope {
		if e.scopeHash[k] != h {
			changed[k] = true
		}
	}
	declChanged := map[string]bool{} // package directories, relative
	for ip, d := range e.pkgs {
		if !d.target {
			continue
		}
		if old := e.snap.Packages[ip]; old == nil || old.DeclHash != d.declHash {
			declChanged[e.rel(d.list.Dir)] = true
		}
	}
	for ip, ps := range e.snap.Packages {
		if d, ok := e.pkgs[ip]; !ok || !d.target {
			for _, f := range ps.Files {
				declChanged[path.Dir(f.Rel)] = true
			}
		}
	}
	scopeDir := func(key string) string {
		if i := strings.IndexByte(key, '#'); i >= 0 {
			return path.Dir(key[:i])
		}
		return ""
	}
	for _, ip := range e.order {
		d := e.pkgs[ip]
		bin := e.snap.Binaries[ip]
		binChanged := bin == nil
		if bin != nil {
			for _, f := range bin.Files {
				if declChanged[path.Dir(f)] {
					binChanged = true
				}
			}
			// What initialization runs is credited to every test of the binary.
			for _, s := range bin.Scopes {
				if changed[s] || declChanged[scopeDir(s)] {
					binChanged = true
				}
			}
		}
		for _, t := range d.tests {
			id := testID(ip, t.Name)
			old := e.snap.Tests[id]
			if e.cfg.NoCache || binChanged || old == nil || old.Hash != t.Hash {
				affected[id] = true
				continue
			}
			for _, s := range old.Scopes {
				if changed[s] || declChanged[scopeDir(s)] {
					affected[id] = true
					break
				}
			}
		}
	}
	return affected
}

type dryTest struct {
	reached, infected, scopes map[string]bool
}

type dryResult struct {
	files     []string
	tests     map[string]*dryTest
	order     []string // test names in the order of their records
	subDurs   map[string]float64
	counts    map[string]int64
	durations map[string]float64
	wall      float64
}

// dryRun collects coverage for the affected tests and carries over the
// coverage of the others.
func (e *engine) dryRun(ctx context.Context, affected map[string]bool) error {
	e.affected = affected
	byPkg := map[string][]string{}
	all := map[string]bool{}
	for _, ip := range e.order {
		d := e.pkgs[ip]
		n := 0
		for _, t := range d.tests {
			if affected[testID(ip, t.Name)] {
				byPkg[ip] = append(byPkg[ip], t.Name)
				n++
			}
		}
		if n > 0 && n == len(d.tests) {
			all[ip] = true
		}
	}
	// Carry over what is still valid.
	for _, ip := range e.order {
		d := e.pkgs[ip]
		for _, t := range d.tests {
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
		if ms.Hits > 0 {
			e.hits[k] = ms.Hits
		}
	}
	if len(byPkg) == 0 {
		return nil
	}
	var pkgs []string
	ntests := 0
	for ip, names := range byPkg {
		pkgs = append(pkgs, ip)
		ntests += len(names)
	}
	sort.Strings(pkgs)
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
		if all[ip] {
			names = nil
		}
		wg.Add(1)
		worker := <-workers
		go func(ip string, names []string) {
			defer wg.Done()
			defer func() { workers <- worker }()
			dr, err := e.runDry(ctx, ip, bins[ip], names, worker)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			e.mergeDry(ip, byPkg[ip], dr)
		}(ip, names)
	}
	wg.Wait()
	e.result.Timing.DryRun = time.Since(dryStart)
	return firstErr
}

func runFilter(names []string) string {
	return "^(" + strings.Join(names, "|") + ")$"
}

func sanitize(ip string) string {
	return strings.NewReplacer("/", "_", ".", "_", " ", "_").Replace(ip)
}

func (e *engine) runDry(ctx context.Context, ip, bin string, names []string, worker int) (*dryResult, error) {
	d := e.pkgs[ip]
	out := filepath.Join(e.cache, "dry", sanitize(ip)+".txt")
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return nil, err
	}
	os.Remove(out)
	args := []string{"-test.count=1", "-test.parallel=1", "-test.v=test2json", "-test.timeout=1h"}
	if names != nil {
		args = append(args, "-test.run="+runFilter(names))
	}
	env := append(e.workerEnv(worker), "GOMUTATOR_MODE=dry", "GOMUTATOR_OUT="+out)
	start := time.Now()
	r := runProcess(ctx, bin, args, d.list.Dir, env, 0)
	wall := time.Since(start).Seconds()
	if r.err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if r.exit != 0 || r.err != nil {
		msg := fmt.Sprintf("%s: %v (exit %d)", ip, ErrBaseline, r.exit)
		if len(r.failed) > 0 {
			msg += "; failing tests: " + strings.Join(r.failed, ", ")
		}
		return nil, fmt.Errorf("%s\n%s", msg, r.tail())
	}
	dr, err := e.parseDry(out)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", ip, err)
	}
	dr.durations = r.durations
	dr.subDurs = r.subDurs
	dr.wall = wall
	return dr, nil
}

func (e *engine) parseDry(path string) (*dryResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("dry run wrote no records (does a TestMain exit before m.Run returns?): %v", err)
	}
	defer f.Close()
	dr := &dryResult{tests: map[string]*dryTest{}, counts: map[string]int64{}}
	var keys [][]string   // file index -> local -> mutant key
	var scopes [][]string // file index -> probe -> scope key
	cur := &dryTest{reached: map[string]bool{}, infected: map[string]bool{}, scopes: map[string]bool{}}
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
			rel := parts[2]
			dr.files = append(dr.files, rel)
			var ks, ss []string
			if fs := e.fileByRel[rel]; fs != nil {
				for _, m := range fs.Mutants {
					if m.Local >= 0 {
						for len(ks) <= m.Local {
							ks = append(ks, "")
						}
						ks[m.Local] = m.Key
					}
				}
				for _, s := range fs.Scopes {
					if s.Probe >= 0 {
						for len(ss) <= s.Probe {
							ss = append(ss, "")
						}
						ss[s.Probe] = s.Key
					}
				}
			}
			keys = append(keys, ks)
			scopes = append(scopes, ss)
		case 'T':
			name := strings.TrimPrefix(strings.TrimPrefix(line, "T"), " ")
			if dr.tests[name] == nil {
				dr.tests[name] = &dryTest{reached: map[string]bool{}, infected: map[string]bool{}, scopes: map[string]bool{}}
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
				if i < len(keys[fi]) {
					return keys[fi][i]
				}
				return ""
			}
			switch line[0] {
			case 'H':
				for i := l; i < l+int(n); i++ {
					if k := key(i); k != "" {
						cur.reached[k] = true
					}
				}
			case 'I':
				if k := key(l); k != "" {
					cur.infected[k] = true
				}
			case 'S':
				if l < len(scopes[fi]) && scopes[fi][l] != "" {
					cur.scopes[scopes[fi][l]] = true
				}
			case 'C':
				if k := key(l); k != "" {
					dr.counts[k] += n
				}
			}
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
	return dr, nil
}

func keysOf(m map[string]bool) []string {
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
	st := dr.tests[""]
	startup := dr.wall - total
	if startup < 0 {
		startup = 0
	}
	e.next.Binaries[ip] = &BinaryState{Files: dr.files, Reached: keysOf(st.reached), Infected: keysOf(st.infected), Scopes: keysOf(st.scopes), Startup: startup}
	for k, c := range dr.counts {
		if c > e.hits[k] {
			e.hits[k] = c
		}
	}
}

// subtests returns the first-level subtests of test n and what n reached
// outside them, or nothing when n has fewer than two subtests or one of them
// ran without the runtime seeing it (its function is not in a test file), so
// that its hits were not told apart.
func subtests(n string, dr *dryResult) ([]SubTest, []string) {
	prefix := n + "/"
	var subs []SubTest
	seen := map[string]bool{}
	for _, name := range dr.order {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok || rest == "" || strings.Contains(rest, "/") {
			continue
		}
		dt := dr.tests[name]
		subs = append(subs, SubTest{Name: rest, Duration: dr.subDurs[name], Reached: keysOf(dt.reached), Infected: keysOf(dt.infected)})
		seen[rest] = true
	}
	for name := range dr.subDurs {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			rest = rest[:i]
		}
		if !seen[rest] {
			return nil, nil
		}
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
