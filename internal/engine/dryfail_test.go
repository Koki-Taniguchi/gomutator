package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestDryRunFailureNames: the tests a failing dry run names are the ones
// testing had as failed, which the host records as they end, not the ones
// lines of the output name (Codex review 23): a test that prints
// "--- FAIL: TestQuiet (0.00s)" and fails had TestQuiet, which passes, named
// beside it. Where there are no whole records (the binary ended at a panic
// before writing them), the output's names stay; with whole records, only
// the output's names of examples, which testing decides after they
// returned, are added to the records' (Codex review 24: with a test and an
// example failing, the example was not named; with an example failing
// alone, a line TestMain printed named a test that passes).
func TestDryRunFailureNames(t *testing.T) {
	endToEnd(t)
	const quiet = "package p\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"testing\"\n)\n\nvar _, _ = fmt.Sprint, os.Exit\n\nfunc TestQuiet(t *testing.T) { _ = F(1) }\n\n"
	const fake = "\tfmt.Println(\"--- FAIL: TestQuiet (0.00s)\")\n"
	const bad = "func ExampleBad() {\n\tfmt.Println(\"one\")\n\t// Output: two\n}\n"
	for _, tc := range []struct{ name, tests, want, wantCand string }{
		{"a line a test printed", quiet + "func TestReal(t *testing.T) {\n" + fake + "\tt.Fatal(\"real baseline failure\")\n}\n", "TestReal", ""},
		{"a subtest fails", quiet + "func TestReal(t *testing.T) {\n" + fake + "\tt.Run(\"sub\", func(t *testing.T) { t.Error(\"no\") })\n}\n", "TestReal", ""},
		{"a cleanup fails", quiet + "func TestReal(t *testing.T) {\n" + fake + "\tt.Cleanup(func() { t.Error(\"late\") })\n}\n", "TestReal", ""},
		{"two fail", quiet + "func TestA(t *testing.T) {\n" + fake + "\tt.Fail()\n}\n\nfunc TestB(t *testing.T) { t.Fail() }\n", "TestA, TestB", ""},
		// No records name it: the output does.
		{"an example fails", quiet + bad, "ExampleBad", ""},
		{"a test panics", quiet + "func TestBoom(t *testing.T) { panic(\"boom\") }\n", "TestBoom", ""},
		{"a test and an example fail", quiet + "func TestReal(t *testing.T) {\n" + fake + "\tt.Fatal(\"real baseline failure\")\n}\n\n" + bad, "TestReal", "ExampleBad"},
		// Review 25 #12: TestMain printing a fake Example FAIL line after a real
		// test failure must not add the passing Example to confirmed failing tests.
		{"a test fails and TestMain prints an example line", quiet + "func TestReal(t *testing.T) { t.Fatal(\"real\") }\n\nfunc ExampleGood() {\n\tfmt.Println(\"ok\")\n\t// Output: ok\n}\n\nfunc TestMain(m *testing.M) {\n\tc := m.Run()\n\tfmt.Println(\"--- FAIL: ExampleGood (0.00s)\")\n\tos.Exit(c)\n}\n", "TestReal", "ExampleGood"},
		{"an example fails and TestMain prints a line", quiet + bad + "\nfunc TestMain(m *testing.M) {\n" + fake + "\tos.Exit(m.Run())\n}\n", "ExampleBad", ""},
		{"an example fails and a test prints an example's line", quiet + bad + "\nfunc ExampleGood() {\n\tfmt.Println(\"one\")\n\t// Output: one\n}\n\n" +
			"func TestPrints(t *testing.T) { fmt.Println(\"--- FAIL: ExampleNone (0.00s)\") }\n", "ExampleBad", ""},
	} {
		dir := module(t, map[string]string{
			"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": tc.tests,
		})
		_, err := Run(t.Context(), Config{Dir: dir, CacheDir: t.TempDir(), Jobs: 1})
		if !errors.Is(err, ErrBaseline) || !strings.Contains(err.Error(), "; failing tests: "+tc.want+"\n") {
			t.Errorf("%s: %v\nwant the failing tests: %s", tc.name, err, tc.want)
		}
		if tc.wantCand != "" && !strings.Contains(err.Error(), "possible failing examples (from output): "+tc.wantCand+"\n") {
			t.Errorf("%s: %v\nwant candidate examples: %s", tc.name, err, tc.wantCand)
		}
	}
}

// TestFailedInDry: the names come from records that are whole only.
func TestFailedInDry(t *testing.T) {
	dir := t.TempDir()
	for i, c := range []struct {
		records string
		want    []string
		whole   bool
	}{
		{"F 0 p/p.go\nT \nT TestA\nH 0 1 2\nD 12 TestA\nX TestA\nX TestB\nE\n", []string{"TestA", "TestB"}, true},
		{"T \nT TestX\nD 12 TestX\nE\n", nil, true},                        // none failed, as the host has it
		{"T \nX TestA\nP\nE\n", nil, false},                                // provisional: tests may run still
		{"T \nX TestA\n", nil, false},                                      // not written to the end
		{"T \nT X TestA\nT P\nT E\nX TestB\nE\n", []string{"TestB"}, true}, // lines of other kinds
		{"", nil, false},
	} {
		path := filepath.Join(dir, "out")
		if err := os.WriteFile(path, []byte(c.records), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, whole := failedInDry(path); !slices.Equal(got, c.want) || whole != c.whole {
			t.Errorf("%d: failedInDry(%q) = %q, %v, want %q, %v", i, c.records, got, whole, c.want, c.whole)
		}
	}
	if got, whole := failedInDry(filepath.Join(dir, "none")); got != nil || whole {
		t.Errorf("no records: %q, %v", got, whole)
	}
}
