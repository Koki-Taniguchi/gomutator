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
// until then: what lookKids goes by.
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

// TestKids: the dry run's records name the tests that ran when a process
// this one started ended (K): the ones hits were credited to since the last
// look, subtests and parallel tests by their top-level test, and all of
// them ("") when none ran.
func TestKids(t *testing.T) {
	dry(t, "")
	a := newT("TestA")
	Enter(a)
	fakeUsage.Minflt++
	a.finish()
	b := newT("TestB") // no process ended as it ran
	Enter(b)
	b.finish()
	c, d, sub := newT("TestC"), newT("TestD"), newT("TestE/sub/deep")
	Enter(c)
	Enter(d)
	Enter(sub)
	fakeUsage.Minflt++
	sub.finish()
	fakeUsage.Minflt++ // TestC and TestD still run
	out := filepath.Join(t.TempDir(), "out.txt")
	if err := flush(out, true); err != nil {
		t.Fatal(err)
	}
	if got, want := kLines(read(t, out)), "K TestA\nK TestC\nK TestD\nK TestE\n"; got != want {
		t.Errorf("records:\n%s\nwant:\n%s", got, want)
	}
	c.finish()
	d.finish()
	fakeUsage.Minflt++ // between the tests: TestMain's, a leaked goroutine's
	Enter(newT("TestF"))
	if err := flush(out, true); err != nil {
		t.Fatal(err)
	}
	if got, want := kLines(read(t, out)), "K \nK TestA\nK TestC\nK TestD\nK TestE\n"; got != want {
		t.Errorf("records after a process ended between tests:\n%s\nwant:\n%s", got, want)
	}
}

func kLines(recs string) string {
	var b strings.Builder
	for line := range strings.Lines(recs) {
		if strings.HasPrefix(line, "K ") {
			b.WriteString(line)
		}
	}
	return b.String()
}

// TestKidsMark: a mutant's run notes, before its end, that a process this
// one started ended (KidsMark); nothing if none did.
func TestKidsMark(t *testing.T) {
	for name, want := range map[string]string{"none": "end 0\n", "one": rt.KidsMark + "\nend 1\n"} {
		path := filepath.Join(t.TempDir(), "entered")
		start(t, "GOMUTATOR_ENTERED="+path)
		exit = func(int) {}
		if name == "one" {
			fakeUsage.Minflt++
		}
		Exiting(0)
		if got := read(t, path); got != want {
			t.Errorf("%s: entered %q, want %q", name, got, want)
		}
	}
}
