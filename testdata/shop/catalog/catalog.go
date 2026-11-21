// Package catalog describes the items of a fictional shop.
package catalog

// units is read by Unit only.
var units = map[string]string{"tea": "cup", "rice": "bag"}

// sizes is read by Largest, and the tests name it too.
var sizes = []string{"S", "M", "L"}

// Unit returns the selling unit of an item.
func Unit(item string) string { return units[item] }

// Largest returns the largest pack size.
func Largest() string { return sizes[len(sizes)-1] }

// Count counts items.
func Count(items []string) int { return len(items) }
