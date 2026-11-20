package order

import "testing"

func TestDeferArg(t *testing.T) {
	if got := DeferArg(&Counter{}); got != 1 {
		t.Fatalf("count after defer = %d, want 1", got)
	}
}

func TestGoArg(t *testing.T) {
	if got := GoArg(&Counter{}); got != 1 {
		t.Fatalf("count after go = %d, want 1", got)
	}
}

func TestBoth(t *testing.T) {
	var c Counter
	if !Both(true, &c) || c.N() != 1 {
		t.Fatalf("Both: count %d", c.N())
	}
}

func TestBranch(t *testing.T) {
	var c Counter
	if Branch(&c) != 1 || c.N() != 1 {
		t.Fatalf("Branch: count %d", c.N())
	}
}

func TestTrim(t *testing.T) {
	var c Counter
	if Trim("xyz", &c) != "yz" || c.N() != 1 {
		t.Fatalf("Trim: count %d", c.N())
	}
}

func TestSum(t *testing.T) {
	if Sum(1, 2) != 3 {
		t.Fatal("Sum")
	}
}

func TestLine(t *testing.T) {
	if got := Line(); got != 77 {
		t.Fatalf("Line = %d, want 77 (instrumentation must keep line numbers)", got)
	}
}

func TestGreeting(t *testing.T) {
	if Greeting() != "en" {
		t.Fatal("Greeting")
	}
}
