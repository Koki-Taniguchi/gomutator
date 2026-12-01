package engine

import (
	"slices"
	"strings"
	"testing"
)

// TestUnion: the sorted union without duplicates; a alone as it is.
func TestUnion(t *testing.T) {
	if got := union([]string{"b", "a"}, nil); !slices.Equal(got, []string{"b", "a"}) {
		t.Errorf("union with nothing: %v", got)
	}
	if got := union([]string{"b", "a", "b"}, []string{"c", "a"}); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("union: %v", got)
	}
}

// TestSubFilter: the filter that runs the subtests chosen, and its seconds:
// the test's own code plus those subtests.
func TestSubFilter(t *testing.T) {
	ts := &TestState{Name: "TestA", Duration: 3, Subs: []SubTest{{Name: "x_y", Duration: 1}, {Name: "z", Duration: 0.5}, {Name: "w.v", Duration: 1}}}
	filter, secs := subFilter(ts, []string{"x_y", "w.v"})
	if filter != `^TestA$/^(x_y|w\.v)$` || secs != 2.5 {
		t.Errorf("filter %q, %v seconds; want ^TestA$/^(x_y|w\\.v)$, 2.5", filter, secs)
	}
	// Subtests timed longer than their test (rounding) leave it no time.
	ts.Duration = 2
	if _, secs := subFilter(ts, []string{"z"}); secs != 0.5 {
		t.Errorf("%v seconds, want 0.5", secs)
	}
}

func TestDryName(t *testing.T) {
	if got := dryName("example.com/m/p q"); !strings.HasPrefix(got, "example_com_m_p_q-") {
		t.Errorf("dryName: %q", got)
	}
	if dryName("a/b.c") == dryName("a/b/c") {
		t.Errorf("a/b.c and a/b/c share %q", dryName("a/b/c"))
	}
}

// TestSubtests: a test's first-level subtests in the order they ran, and
// what it reached outside them; none when it has fewer than two or one ran
// unobserved.
func TestSubtests(t *testing.T) {
	reached := func(keys ...string) *dryTest {
		dt := &dryTest{reached: map[string]bool{}, infected: map[string]bool{}}
		for _, k := range keys {
			dt.reached[k] = true
		}
		return dt
	}
	dr := &dryResult{
		order: []string{"TestA", "TestA/", "TestA/two", "TestA/one", "TestA/two/deep", "TestAB/x", "TestB/x"},
		tests: map[string]*dryTest{
			"TestA": reached("k1"), "TestA/": reached("k3", "k2"), "TestA/two": reached("k4"), "TestA/one": reached(),
			"TestA/two/deep": reached("k5"), "TestAB/x": reached(), "TestB/x": reached(),
		},
		subDurs: map[string]float64{"TestA/one": 0.5, "TestA/two": 1, "TestA/two/deep": 0.25, "TestAB/x": 1, "TestB/x": 1},
	}
	subs, body := subtests("TestA", dr)
	if len(subs) != 2 || subs[0].Name != "two" || subs[1].Name != "one" || subs[0].Duration != 1 ||
		!slices.Equal(subs[0].Reached, []string{"k4"}) || !slices.Equal(body, []string{"k2", "k3"}) {
		t.Errorf("subtests %+v, body %v", subs, body)
	}
	if subs, _ := subtests("TestB", dr); subs != nil {
		t.Errorf("one subtest: %+v", subs)
	}
	dr.subDurs["TestA/three"] = 1 // ran where the runtime did not see it
	if subs, _ := subtests("TestA", dr); subs != nil {
		t.Errorf("a subtest unobserved: %+v", subs)
	}
}

// TestReusable: when a verdict of an earlier run still holds.
func TestReusable(t *testing.T) {
	e := &engine{next: &Snapshot{Tests: map[string]*TestState{"t1": {Fingerprint: "f1"}, "t2": {Fingerprint: "f2"}}}}
	killed := &MutantState{Status: Killed, ScopeHash: "s", Killer: "t1", Covering: map[string]string{"t1": "f1"}}
	crash := &MutantState{Status: Killed, ScopeHash: "s", Covering: map[string]string{"t1": "f1", "t2": "f2"}}
	timeout := &MutantState{Status: Timeout, ScopeHash: "s", Covering: map[string]string{"t1": "f1", "t2": "f2"}}
	survived := &MutantState{Status: Survived, ScopeHash: "s", Covering: map[string]string{"t1": "f1", "t2": "f2"}}
	stale := &MutantState{Status: Survived, ScopeHash: "s", Covering: map[string]string{"t1": "old"}}
	notInfected := &MutantState{Status: Survived, Reason: ReasonNotInfected, ScopeHash: "s"}
	for _, c := range []struct {
		name  string
		old   *MutantState
		scope string
		cands []string
		want  bool
	}{
		{"no verdict", nil, "s", []string{"t1"}, false},
		{"changed code", killed, "other", []string{"t1"}, false},
		{"killer unchanged", killed, "s", []string{"t2", "t1"}, true},
		{"killer no longer covers", killed, "s", []string{"t2"}, false},
		{"crash, same tests", crash, "s", []string{"t1", "t2"}, true},
		{"crash, fewer tests", crash, "s", []string{"t1"}, false},
		{"timeout, fewer tests", timeout, "s", []string{"t1"}, false},
		{"survivor, fewer tests", survived, "s", []string{"t2"}, true},
		{"survivor, a new test", survived, "s", []string{"t1", "t3"}, false},
		{"survivor, a changed test", stale, "s", []string{"t1"}, false},
		{"not infected", notInfected, "s", nil, false},
		{"not reached", &MutantState{Status: NoCoverage, ScopeHash: "s"}, "s", nil, false},
	} {
		if got := e.reusable(c.old, c.scope, c.cands); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	e.next.Tests["t1"] = &TestState{Fingerprint: "changed"}
	if e.reusable(killed, "s", []string{"t1"}) {
		t.Error("killer changed: reused")
	}
	delete(e.next.Tests, "t1")
	if e.reusable(killed, "s", []string{"t1"}) {
		t.Error("killer gone: reused")
	}
}
