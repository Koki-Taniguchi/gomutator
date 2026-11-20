// Package price computes prices of a fictional shop.
package price

import (
	"errors"
	"log/slog"
	"strings"
)

// ErrNegative is returned for negative amounts.
var ErrNegative = errors.New("negative amount")

// Discount returns the discount rate in percent for a quantity.
func Discount(qty int) int {
	if qty >= 10 {
		return 10
	}
	if qty > 100 {
		return 20 // never reached: the first branch wins
	}
	return 0
}

// Total returns qty*unit minus the discount.
func Total(qty, unit int) (int, error) {
	if qty < 0 || unit < 0 {
		return 0, ErrNegative
	}
	sum := qty * unit
	return sum - sum*Discount(qty)/100, nil
}

// Label normalizes a product label.
func Label(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		slog.Warn("empty label")
	}
	return strings.ToUpper(s)
}

// Tax is not tested at all.
func Tax(amount int) int {
	return amount * 8 / 100
}
