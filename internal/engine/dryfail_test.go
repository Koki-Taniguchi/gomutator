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
// beside it. Where the records name none (the binary ended at a panic
// before writing them; an example, which testing decides after it), the
// output's names stay.
func TestDryRunFailureNames(t *testing.T) {
	endToEnd(t)
	const quiet = "package p\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nvar _ = fmt.Sprint\n\nfunc TestQuiet(t *testing.T) { _ = F(1) }\n\n"
	const fake = "\tfmt.Println(\"--- FAIL: TestQuiet (0.00s)\")\n"
	for _, tc := range []struct{ name, tests, want string }{
		{"a line a test printed", quiet + "func TestReal(t *testing.T) {\n" + fake + "\tt.Fatal(\"real baseline failure\")\n}\n", "TestReal"},
		{"a subtest fails", quiet + "func TestReal(t *testing.T) {\n" + fake + "\tt.Run(\"sub\", func(t *testing.T) { t.Error(\"no\") })\n}\n", "TestReal"},
		{"a cleanup fails", quiet + "func TestReal(t *testing.T) {\n" + fake + "\tt.Cleanup(func() { t.Error(\"late\") })\n}\n", "TestReal"},
		{"two fail", quiet + "func TestA(t *testing.T) {\n" + fake + "\tt.Fail()\n}\n\nfunc TestB(t *testing.T) { t.Fail() }\n", "TestA, TestB"},
		// No records name it: the output does.
		{"an example fails", quiet + "func ExampleBad() {\n\tfmt.Println(\"one\")\n\t// Output: two\n}\n", "ExampleBad"},
		{"a test panics", quiet + "func TestBoom(t *testing.T) { panic(\"boom\") }\n", "TestBoom"},
	} {
		dir := module(t, map[string]string{
			"p/p.go":      "package p\n\nfunc F(x int) bool { return x == 0 }\n",
			"p/p_test.go": tc.tests,
		})
		_, err := Run(t.Context(), Config{Dir: dir, CacheDir: t.TempDir(), Jobs: 1})
		if !errors.Is(err, ErrBaseline) || !strings.Contains(err.Error(), "; failing tests: "+tc.want+"\n") {
			t.Errorf("%s: %v\nwant the failing tests: %s", tc.name, err, tc.want)
		}
	}
}

// TestFailedInDry: the names come from records that are whole only.
func TestFailedInDry(t *testing.T) {
	dir := t.TempDir()
	for i, c := range []struct {
		records string
		want    []string
	}{
		{"F 0 p/p.go\nT \nT TestA\nH 0 1 2\nD 12 TestA\nX TestA\nX TestB\nE\n", []string{"TestA", "TestB"}},
		{"T \nT TestX\nD 12 TestX\nE\n", nil},                        // none failed, as the host has it
		{"T \nX TestA\nP\nE\n", nil},                                 // provisional: tests may run still
		{"T \nX TestA\n", nil},                                       // not written to the end
		{"T \nT X TestA\nT P\nT E\nX TestB\nE\n", []string{"TestB"}}, // lines of other kinds
		{"", nil},
	} {
		path := filepath.Join(dir, "out")
		if err := os.WriteFile(path, []byte(c.records), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := failedInDry(path); !slices.Equal(got, c.want) {
			t.Errorf("%d: failedInDry(%q) = %q, want %q", i, c.records, got, c.want)
		}
	}
	if got := failedInDry(filepath.Join(dir, "none")); got != nil {
		t.Errorf("no records: %q", got)
	}
}
