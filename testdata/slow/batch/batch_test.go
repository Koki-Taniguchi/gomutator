package batch

import (
	"testing"
	"time"
)

// TestBatch is slow, and its subtests use what the first one prepares.
func TestBatch(t *testing.T) {
	var qs []int
	t.Run("setup", func(t *testing.T) {
		time.Sleep(400 * time.Millisecond)
		qs = []int{1, 2, 3}
	})
	t.Run("sum", func(t *testing.T) {
		time.Sleep(400 * time.Millisecond)
		if Sum(qs) != 6 {
			t.Fatal("sum")
		}
	})
	t.Run("pick", func(t *testing.T) {
		time.Sleep(400 * time.Millisecond)
		if Pick(qs, 1) != 2 {
			t.Fatal("pick")
		}
	})
}
