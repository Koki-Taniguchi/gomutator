//go:build unix

package host

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	rt "github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// TestChildUsage: what the system tells of the processes this one started
// is other each time one of them ended and was waited for, and the same
// until then: startedKids needs more than it for the ones not waited for
// (TestHasChildren).
func TestChildUsage(t *testing.T) {
	seen := realChildUsage()
	for i := range 3 {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := cmd.Process.Wait(); err != nil {
			t.Fatal(err)
		}
		u := realChildUsage()
		if u == seen || u == (usage{}) {
			t.Errorf("process %d ended: the usage %+v is as before", i, u)
		}
		seen = u
		if realChildUsage() != seen {
			t.Errorf("process %d: the usage changed with no process ending", i)
		}
	}
	// A process that was not waited for does not count yet.
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(out); err != nil { // its output closed: it ended, or does
		t.Fatal(err)
	}
	if realChildUsage() != seen {
		t.Error("the usage changed before the process was waited for")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if realChildUsage() == seen {
		t.Error("the usage is as before the process was waited for")
	}
}

// kidsCases are the ways the system tells that the process started
// another: by what the ones waited for used, or by one that is still its
// child.
var kidsCases = []struct {
	name string
	set  func()
	want bool
}{
	{"no process", func() {}, false},
	{"one waited for", func() { fakeUsage.Minflt++ }, true},
	{"one not waited for", func() { fakeChildren = true }, true},
	{"both", func() { fakeUsage.Minflt++; fakeChildren = true }, true},
}

// TestKids: the dry run's records say that the binary started a process
// (K), whether it waited for it or not, and not which test ran then: the
// test that waits for a process need not be the one that started it, nor
// the one that read what it wrote (Codex review 24, 8: K named the test
// that waited, and the one that read ran for no mutant). The provisional
// records and the final ones say the same.
func TestKids(t *testing.T) {
	for _, c := range kidsCases {
		dry(t, "")
		a := newT("TestA")
		Enter(a)
		c.set()
		a.finish()
		Enter(newT("TestB"))
		want := ""
		if c.want {
			want = "K\n"
		}
		for _, provisional := range []bool{true, false} {
			out := filepath.Join(t.TempDir(), "out.txt")
			if err := flush(out, provisional); err != nil {
				t.Fatal(err)
			}
			if got := kLines(read(t, out)); got != want {
				t.Errorf("%s, provisional %v: records %q, want %q", c.name, provisional, got, want)
			}
		}
	}
}

func kLines(recs string) string {
	var b strings.Builder
	for line := range strings.Lines(recs) {
		if strings.HasPrefix(line, "K") {
			b.WriteString(line)
		}
	}
	return b.String()
}

// TestKidsMark: a mutant's run notes, before its end, that the binary
// started a process (KidsMark), waited for or not; nothing if it started
// none.
func TestKidsMark(t *testing.T) {
	for _, c := range kidsCases {
		want := "end 0\n"
		if c.want {
			want = rt.KidsMark + "\nend 1\n"
		}
		path := filepath.Join(t.TempDir(), "entered")
		start(t, "GOMUTATOR_ENTERED="+path)
		exit = func(int) {}
		c.set()
		Exiting(0)
		if got := read(t, path); got != want {
			t.Errorf("%s: entered %q, want %q", c.name, got, want)
		}
	}
}
