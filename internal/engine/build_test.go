package engine

import (
	"fmt"
	"testing"
)

func TestBatches(t *testing.T) {
	for _, c := range []struct {
		pkgs []string
		want string
	}{
		{nil, "[]"},
		{[]string{"m/a", "m/b"}, "[[m/a m/b]]"},
		{[]string{"m/x/util", "m/util", "m/y/util", "m/z", "m/v2", "x/m"}, "[[m/x/util m/z m/v2] [m/util x/m] [m/y/util]]"},
		{[]string{"m/a/v2", "m/a", "m/b/v2"}, "[[m/a/v2 m/b/v2] [m/a]]"},
	} {
		if got := fmt.Sprint(batches(c.pkgs)); got != c.want {
			t.Errorf("%v: %s, want %s", c.pkgs, got, c.want)
		}
	}
}

func TestCompileErrors(t *testing.T) {
	e := &engine{root: "/m", cache: "/m/.gomutator"}
	got := e.compileErrors(`# example.com/m/p [example.com/m/p.test]
p/p.go:3:14: undefined: x
	/m/.gomutator/overlay/q/q.go:12:2: cannot use y (variable of type int) as string value
/m/r/r.go:7:1: missing return
./s.go:1:9: syntax error
/elsewhere/x.go:2:3: not in the module
note: module requires Go 1.27
p/p_test.go:x:1: no position
`)
	if fmt.Sprint(got) != "[{p/p.go 3 14} {q/q.go 12 2} {r/r.go 7 1} {s.go 1 9} {../elsewhere/x.go 2 3}]" {
		t.Errorf("errors %v", got)
	}
}
