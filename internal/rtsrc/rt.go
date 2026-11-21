// Package rtsrc is the runtime that instrumented sources call into.
//
// It is not imported by gomutator itself at run time: its source is embedded
// (see embed.go) and written into the target module through the build overlay
// as a new package, so that every instrumented package and every test file of
// one test binary share a single copy of this state.
//
// Environment:
//
//	GOMUTATOR_MODE=dry      record per-test reach, infection and scope hits
//	GOMUTATOR_OUT=<file>    where the dry run writes its records
//	GOMUTATOR_ACTIVE=<f>#<i> activate mutant i of file f
//	GOMUTATOR_HITLIMIT=<n>  exit with code 97 once the active mutant ran n times
package rtsrc

import (
	"bufio"
	"errors"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// HitLimitExit is the exit code of a run stopped by the hit limit.
const HitLimitExit = 97

var (
	// Dry is true in the dry run (coverage collection).
	Dry bool
	// Err is the error returned by function-value mutants of error results.
	Err = errors.New("gomutator: injected error")

	activeFile  string
	activeLocal = -1
	hitLimit    int64
	actHits     atomic.Int64

	mu    sync.Mutex
	files []*File
	keys  []string
	order []string
	recs  = map[string][]entry{}
	epoch atomic.Uint32

	// Attribution: a hit is credited to every top-level test that is running
	// (entered, not paused in t.Parallel, not finished) and to every test that
	// left goroutines behind. With none of them, it is credited to "" (all
	// tests of the binary). It is also credited to the running first-level
	// subtests ("Test/sub") and to the ones that left goroutines behind, and
	// to "Test/" while Test runs its own code (no subtest of it runs), so
	// that a slow test can be narrowed down to the subtests that reach a
	// mutant. "Test/" is only written for tests that have subtests.
	states  = map[any]*tstate{}
	running = map[string]int{}
	leakers = map[string]int{} // test -> goroutines when it started
	example string
	credit  []string
	hadSub  = map[string]bool{} // top-level tests that started a subtest
)

type tstate struct {
	name   string
	sub    string // the first-level subtest t belongs to, "" for a top-level test
	top    bool
	first  bool // t is a first-level subtest
	active bool
	baseG  int
}

func (st *tstate) run(d int) {
	running[st.name] += d
	if st.sub != "" {
		running[st.sub] += d
	}
}

type entry struct {
	kind  byte
	file  int32
	local int32
	n     int32
}

func init() {
	if os.Getenv("GOMUTATOR_MODE") == "dry" {
		Dry = true
		epoch.Store(1)
		order = append(order, "")
		recs[""] = nil
	}
	if a := os.Getenv("GOMUTATOR_ACTIVE"); a != "" {
		if i := strings.LastIndexByte(a, '#'); i >= 0 {
			if n, err := strconv.Atoi(a[i+1:]); err == nil {
				activeFile, activeLocal = a[:i], n
			}
		}
	}
	hitLimit, _ = strconv.ParseInt(os.Getenv("GOMUTATOR_HITLIMIT"), 10, 64)
}

// File is the per-file state of an instrumented source file.
type File struct {
	idx    int32
	active int
	seen   []atomic.Uint32
	inf    []atomic.Uint32
	scopes []atomic.Uint32
	counts []atomic.Int64
}

// Register is called once per instrumented file during package initialization.
func Register(key string, mutants, scopes int) *File {
	f := &File{active: -1}
	if key == activeFile {
		f.active = activeLocal
	}
	if Dry {
		f.seen = make([]atomic.Uint32, mutants)
		f.inf = make([]atomic.Uint32, mutants)
		f.scopes = make([]atomic.Uint32, scopes)
		f.counts = make([]atomic.Int64, mutants)
		mu.Lock()
		f.idx = int32(len(files))
		files = append(files, f)
		keys = append(keys, key)
		mu.Unlock()
	}
	return f
}

// V returns 0 when none of the mutants b..b+n-1 is active, and k when mutant
// b+k-1 is. In the dry run it records that the current test reached them.
func (f *File) V(b, n int) int {
	if Dry {
		f.hit(b, n)
	}
	if d := f.active - b; d >= 0 && d < n {
		return act(d + 1)
	}
	return 0
}

// I records that the current test infected mutant i (its value differs from
// the original's). Only called in the dry run.
func (f *File) I(i int) {
	if !Dry {
		return
	}
	e := epoch.Load()
	if f.inf[i].Load() == e {
		return
	}
	f.inf[i].Store(e)
	add('I', f.idx, i, 1)
}

// S records that the current test entered scope (function) i.
func (f *File) S(i int) {
	if !Dry {
		return
	}
	e := epoch.Load()
	if f.scopes[i].Load() == e {
		return
	}
	f.scopes[i].Store(e)
	add('S', f.idx, i, 1)
}

func (f *File) hit(b, n int) {
	f.counts[b].Add(1)
	e := epoch.Load()
	if f.seen[b].Load() == e {
		return
	}
	f.seen[b].Store(e)
	add('H', f.idx, b, n)
}

func add(kind byte, file int32, local, n int) {
	e := entry{kind: kind, file: file, local: int32(local), n: int32(n)}
	mu.Lock()
	if len(credit) == 0 {
		recs[""] = append(recs[""], e)
	}
	for _, name := range credit {
		recs[name] = append(recs[name], e)
	}
	mu.Unlock()
}

func act(k int) int {
	if hitLimit > 0 && actHits.Add(1) > hitLimit {
		os.Stderr.WriteString("gomutator: hit limit exceeded\n")
		os.Exit(HitLimitExit)
	}
	return k
}

// Enter marks the start (or the resumption after t.Parallel) of the test t,
// a *testing.T or *testing.F. Hits are attributed to t's top-level test.
func Enter(t any) {
	if !Dry {
		return
	}
	n, ok := t.(interface{ Name() string })
	if !ok {
		return
	}
	full := n.Name()
	mu.Lock()
	defer mu.Unlock()
	st := states[t]
	if st == nil {
		st = &tstate{name: topName(full), sub: subName(full), top: !strings.Contains(full, "/")}
		st.first = st.sub == full
		states[t] = st
		if st.first {
			hadSub[st.name] = true
		}
		if st.top || st.first {
			st.baseG = runtime.NumGoroutine()
			pruneLeakers(st.baseG)
		}
		if c, ok := t.(interface{ Cleanup(func()) }); ok {
			c.Cleanup(func() { leave(t) })
		}
	}
	if !st.active {
		st.active = true
		st.run(1)
		recompute()
	}
}

// Pause is called right before t.Parallel(): the test stops running until
// the testing package resumes it.
func Pause(t any) {
	if !Dry {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if st := states[t]; st != nil && st.active {
		st.active = false
		st.run(-1)
		recompute()
	}
}

func leave(t any) {
	mu.Lock()
	defer mu.Unlock()
	st := states[t]
	if st == nil {
		return
	}
	if st.active {
		st.active = false
		st.run(-1)
	}
	if (st.top || st.first) && runtime.NumGoroutine() > st.baseG {
		if st.top {
			leakers[st.name] = st.baseG
		} else {
			leakers[st.sub] = st.baseG
		}
	}
	delete(states, t)
	recompute()
}

// pruneLeakers forgets tests whose goroutines are gone, judged by the count.
func pruneLeakers(now int) {
	for name, base := range leakers {
		if now <= base {
			delete(leakers, name)
		}
	}
}

// EnterName is Enter for examples, which have no *testing.T and run one at a
// time after the tests.
func EnterName(name string) {
	if !Dry {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if example != "" {
		running[example]--
	}
	example = name
	running[name]++
	recompute()
}

func topName(name string) string {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[:i]
	}
	return name
}

// subName returns "Test/sub" for a subtest at any depth below Test/sub.
func subName(name string) string {
	i := strings.IndexByte(name, '/')
	if i < 0 {
		return ""
	}
	if j := strings.IndexByte(name[i+1:], '/'); j >= 0 {
		return name[:i+1+j]
	}
	return name
}

// recompute sets the tests that hits are credited to; called with mu held.
func recompute() {
	var c []string
	inSub := map[string]bool{}
	for name, n := range running {
		if n > 0 {
			c = append(c, name)
			if i := strings.IndexByte(name, '/'); i >= 0 {
				inSub[name[:i]] = true
			}
		}
	}
	for name, n := range running {
		if n > 0 && !strings.Contains(name, "/") && !inSub[name] {
			c = append(c, name+"/")
		}
	}
	for name := range leakers {
		if running[name] <= 0 {
			c = append(c, name)
		}
	}
	sort.Strings(c)
	for _, name := range c {
		if _, ok := recs[name]; !ok {
			order = append(order, name)
			recs[name] = nil
		}
	}
	credit = c
	epoch.Add(1)
}

// Run replaces m.Run() in TestMain: it runs the tests and writes the dry run's records.
func Run(m interface{ Run() int }) int {
	code := m.Run()
	if Dry {
		if err := flush(os.Getenv("GOMUTATOR_OUT")); err != nil {
			os.Stderr.WriteString("gomutator: " + err.Error() + "\n")
			if code == 0 {
				code = 1
			}
		}
	}
	return code
}

func flush(path string) error {
	if path == "" {
		return errors.New("GOMUTATOR_OUT is not set")
	}
	mu.Lock()
	defer mu.Unlock()
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(out)
	for i, k := range keys {
		w.WriteString("F " + strconv.Itoa(i) + " " + k + "\n")
	}
	for _, name := range order {
		if top, ok := strings.CutSuffix(name, "/"); ok && !hadSub[top] {
			continue
		}
		w.WriteString("T " + name + "\n")
		for _, e := range recs[name] {
			w.WriteByte(e.kind)
			w.WriteString(" " + strconv.Itoa(int(e.file)) + " " + strconv.Itoa(int(e.local)) + " " + strconv.Itoa(int(e.n)) + "\n")
		}
	}
	for i, f := range files {
		for j := range f.counts {
			if c := f.counts[j].Load(); c > 0 {
				w.WriteString("C " + strconv.Itoa(i) + " " + strconv.Itoa(j) + " " + strconv.FormatInt(c, 10) + "\n")
			}
		}
	}
	w.WriteString("E\n")
	if err := w.Flush(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
