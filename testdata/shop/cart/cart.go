// Package cart holds items of a fictional shop.
package cart

import "example.com/shop/price"

// Item is a line of the cart.
type Item struct {
	Name string
	Qty  int
	Unit int
}

// Cart is a list of items.
type Cart struct {
	Items []Item
	log   []string
}

// Add adds an item and records it.
func (c *Cart) Add(it Item) {
	c.Items = append(c.Items, it)
	c.record(it.Name)
}

func (c *Cart) record(name string) { c.log = append(c.log, name) }

// Sum returns the total of the cart.
func (c *Cart) Sum() int {
	total := 0
	for _, it := range c.Items {
		v, err := price.Total(it.Qty, it.Unit)
		if err != nil {
			continue
		}
		total += v
	}
	return total
}

// Empty reports whether the cart has no items.
func (c *Cart) Empty() bool { return len(c.Items) == 0 }
