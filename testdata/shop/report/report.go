// Package report formats amounts; it has no tests.
package report

import "fmt"

// Yen formats an amount.
func Yen(n int) string { return fmt.Sprintf("%d yen", n) }
