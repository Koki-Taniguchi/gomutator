package catalog

import "testing"

func TestUnit(t *testing.T) {
	if Unit("tea") != "cup" {
		t.Fatal("unit")
	}
}

func TestLargest(t *testing.T) {
	if Largest() != "L" || len(sizes) != 3 {
		t.Fatal("largest")
	}
}

func TestCount(t *testing.T) {
	if Count([]string{"a"}) != 1 {
		t.Fatal("count")
	}
}
