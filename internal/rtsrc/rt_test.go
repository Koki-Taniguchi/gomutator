package rtsrc

import (
	"os"
	"path/filepath"
	"runtime"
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
	for i := len(t.cleanups) - 1; i >= 0; i-- {
		t.cleanups[i]()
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
	states, running, leakers, example, credit = map[any]*tstate{}, map[string]int{}, map[string]int{}, "", nil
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

	for local, want := range map[int]string{0: "", 1: "TestB", 2: "TestA,TestB", 3: "TestA"} {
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
	if got := strings.Join(credited(5), ","); got != "TestC,TestD" {
		t.Errorf("hit of a leaked goroutine credited to %q, want both tests", got)
	}
	for deadline := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > base && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond) // let the goroutine exit
	}
	e := newT("TestE")
	Enter(e)
	f.V(6, 1)
	e.finish()
	if got := strings.Join(credited(6), ","); got != "TestE" {
		t.Errorf("after the goroutine ended, hit credited to %q", got)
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
