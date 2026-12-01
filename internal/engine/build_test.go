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
