package price

import "testing"

func TestDiscount(t *testing.T) {
	if Discount(20) != 10 || Discount(1) != 0 {
		t.Fatal("discount")
	}
}

func TestTotal(t *testing.T) {
	got, err := Total(2, 50)
	if err != nil || got != 100 {
		t.Fatalf("Total = %d, %v", got, err)
	}
	if _, err := Total(-1, 1); err == nil {
		t.Fatal("want error")
	}
}

func TestLabel(t *testing.T) {
	// Runs Label but checks nothing about the result.
	_ = Label(" tea ")
}
