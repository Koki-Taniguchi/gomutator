package batch

import (
	"testing"
	"time"
)

// TestBatch is slow, and its subtests use what the first one prepares.
func TestBatch(t *testing.T) {
	var qs []int
	t.Run("setup", func(t *testing.T) {
		time.Sleep(200 * time.Millisecond)
		qs = []int{1, 2, 3}
	})
	t.Run("sum", func(t *testing.T) {
		time.Sleep(200 * time.Millisecond)
		if Sum(qs) != 6 {
			t.Fatal("sum")
		}
	})
	t.Run("pick", func(t *testing.T) {
		time.Sleep(200 * time.Millisecond)
		if Pick(qs, 1) != 2 {
			t.Fatal("pick")
		}
	})
	t.Run("count", func(t *testing.T) {
		time.Sleep(800 * time.Millisecond)
		if len(qs) != 3 {
			t.Fatal("count")
		}
	})
}

var left int

// TestFlow is slow, and a later subtest checks what an earlier one computed.
func TestFlow(t *testing.T) {
	t.Run("write", func(t *testing.T) {
		left = Count(1, 1)
	})
	t.Run("check", func(t *testing.T) {
		time.Sleep(600 * time.Millisecond)
		if left != 0 {
			t.Fatal(left)
		}
	})
	t.Run("idle", func(t *testing.T) {
		time.Sleep(600 * time.Millisecond)
	})
}
