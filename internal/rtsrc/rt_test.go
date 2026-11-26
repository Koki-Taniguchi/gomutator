package rtsrc

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeT struct {
	name     string
	cleanups []func()
}

func (t *fakeT) Name() string     { return t.name }
func (t *fakeT) Cleanup(f func()) { t.cleanups = append(t.cleanups, f) }
func (t *fakeT) finish() {
	for _, v := range slices.Backward(t.cleanups) {
		v()
	}
}
func newT(name string) *fakeT { return &fakeT{name: name} }

func credited(local int) []string {
	mu.Lock()
	defer mu.Unlock()
	var names []string
	for _, name := range order {
		for _, e := range recs[name] {
			if e.kind == 'H' && int(e.local) == local {
				names = append(names, name)
				break
			}
		}
	}
	return names
}

func dry(t *testing.T) *File {
	t.Helper()
	Dry = true
	order, recs, files, keys = []string{""}, map[string][]entry{"": nil}, nil, nil
	states, running, leakers, example, credit, hadSub = map[any]*tstate{}, map[string]int{}, map[string]int{}, "", nil, map[string]bool{}
	epoch.Store(1)
	t.Cleanup(func() { Dry = false })
	return Register("p/p.go", 10, 1)
}

func TestAttribution(t *testing.T) {
	f := dry(t)
	f.V(0, 1) // before any test: static
	a := newT("TestA")
	Enter(a)
	Pause(a) // t.Parallel(): A waits
	b := newT("TestB")
	Enter(b)
	sub := newT("TestB/sub")
	Enter(sub)
	f.V(1, 1) // only B runs
	sub.finish()
	Enter(a) // A resumes while B still runs
	f.V(2, 1)
	b.finish()
	f.V(3, 1) // only A
	a.finish()

	for local, want := range map[int]string{0: "", 1: "TestB,TestB/sub", 2: "TestA,TestA/,TestB,TestB/", 3: "TestA,TestA/"} {
		if got := strings.Join(credited(local), ","); got != want {
			t.Errorf("hit %d credited to %q, want %q", local, got, want)
		}
	}
}

func TestSubtestAttribution(t *testing.T) {
	f := dry(t)
	top := newT("TestT")
	Enter(top)
	f.V(0, 1) // the parent's own code
	one := newT("TestT/one")
	Enter(one)
	deep := newT("TestT/one/deep")
	Enter(deep)
	f.V(1, 1)
	deep.finish()
	one.finish()
	two := newT("TestT/two")
	Enter(two)
	Pause(two) // t.Parallel(): waits for the parent
	f.V(2, 1)
	Enter(two)
	f.V(3, 1)
	two.finish()
	top.finish()

	for local, want := range map[int]string{0: "TestT,TestT/", 1: "TestT,TestT/one", 2: "TestT,TestT/", 3: "TestT,TestT/two"} {
		if got := strings.Join(credited(local), ","); got != want {
			t.Errorf("hit %d credited to %q, want %q", local, got, want)
		}
	}
}

func TestLeakedGoroutine(t *testing.T) {
	f := dry(t)
	base := runtime.NumGoroutine()
	c := newT("TestC")
	Enter(c)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { <-stop; f.V(5, 1); close(done) }()
	c.finish() // C leaves a goroutine behind
	d := newT("TestD")
	Enter(d)
	close(stop)
	<-done // C's goroutine hits while D runs
	d.finish()
	if got := strings.Join(credited(5), ","); got != "TestC,TestD,TestD/" {
		t.Errorf("hit of a leaked goroutine credited to %q, want both tests", got)
	}
	for deadline := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > base && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond) // let the goroutine exit
	}
	e := newT("TestE")
	Enter(e)
	f.V(6, 1)
	e.finish()
	if got := strings.Join(credited(6), ","); got != "TestE,TestE/" {
		t.Errorf("after the goroutine ended, hit credited to %q", got)
	}
}

func TestSubtestLeakedGoroutine(t *testing.T) {
	f := dry(t)
	top := newT("TestT")
	Enter(top)
	one := newT("TestT/one")
	Enter(one)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { <-stop; f.V(0, 1); close(done) }()
	one.finish() // one leaves a goroutine behind
	two := newT("TestT/two")
	Enter(two)
	close(stop)
	<-done
	two.finish()
	top.finish()
	if got := strings.Join(credited(0), ","); got != "TestT,TestT/one,TestT/two" {
		t.Errorf("hit of a subtest's leaked goroutine credited to %q", got)
	}
}

func TestFlushFailsWithoutDirectory(t *testing.T) {
	dry(t)
	if err := flush(filepath.Join(t.TempDir(), "missing", "out.txt")); err == nil {
		t.Fatal("flush into a missing directory succeeded")
	}
	out := filepath.Join(t.TempDir(), "out.txt")
	if err := flush(out); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	if !strings.HasSuffix(string(b), "E\n") {
		t.Errorf("records lack the end marker:\n%s", b)
	}
}
