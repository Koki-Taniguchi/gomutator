package p

import (
	"fmt"
	tt "testing"
)

type fixture struct{ n int }

var shared = fixture{n: 1}

func helper(t *tt.T, want int) {
	t.Helper()
	if shared.n != want {
		t.Fatal("bad")
	}
}

func TestMain(m *tt.M) {
	setup()
	code := m.Run()
	_ = code
}

func setup() {}

func TestPlain(t *tt.T) {
	helper(t, 1)
}

func TestParallel(t *tt.T) {
	t.Parallel()
	t.Run("sub", func(st *tt.T) {
		st.Parallel()
		helper(st, 1)
	})
	t.Run("anon", func(_ *tt.T) {})
}

func TestUnnamed(*tt.T) {}

func FuzzF(f *tt.F) {
	f.Fuzz(func(t *tt.T, s string) { _ = s })
}

func BenchmarkB(b *tt.B) {
	for b.Loop() {
	}
}

func ExampleHello() {
	fmt.Println("hello")
	// Output: hello
}

func (fixture) TestMethod(t *tt.T) {}

// BenchmarkHelper is no benchmark: it takes no *testing.B.
func BenchmarkHelper(n int) int { return n }
