package gitdiff

import "testing"

func TestParse(t *testing.T) {
	diff := `diff --git a.go a.go
--- a.go
+++ a.go
@@ -3 +3 @@ func F() {
-	return 1
+	return 2
@@ -10,2 +10,0 @@ func G() {
@@ -20,0 +19,3 @@
+x
+y
+z
diff --git old.go old.go
--- old.go
+++ /dev/null
@@ -1,3 +0,0 @@
`
	c := Parse([]byte(diff))
	for _, tc := range []struct {
		start, end int
		want       bool
	}{{3, 3, true}, {4, 9, false}, {10, 10, true}, {11, 11, true}, {12, 18, false}, {21, 30, true}, {22, 30, false}} {
		if got := c.Touches("a.go", tc.start, tc.end); got != tc.want {
			t.Errorf("Touches(%d, %d) = %v", tc.start, tc.end, got)
		}
	}
	if len(c.Ranges["old.go"]) != 0 || len(c.Ranges["/dev/null"]) != 0 {
		t.Errorf("deleted file has ranges: %v", c.Ranges)
	}
}
