// Package batch processes orders of a fictional shop in bulk.
package batch

// Sum adds the quantities.
func Sum(qs []int) int {
	t := 0
	for _, q := range qs {
		t += q
	}
	return t
}

// Pick returns the i-th quantity, or -1 when there is none.
func Pick(qs []int, i int) int {
	if i < len(qs) {
		return qs[i]
	}
	return -1
}

// Count returns how many of a are left after b.
func Count(a, b int) int {
	return a - b
}
