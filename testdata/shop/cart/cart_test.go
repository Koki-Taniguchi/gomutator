package cart_test

import (
	"testing"

	"example.com/shop/cart"
)

func TestSum(t *testing.T) {
	var c cart.Cart
	c.Add(cart.Item{Name: "tea", Qty: 12, Unit: 100})
	c.Add(cart.Item{Name: "cup", Qty: 1, Unit: 30})
	if got := c.Sum(); got != 1110 {
		t.Fatalf("Sum = %d", got)
	}
}

func TestEmpty(t *testing.T) {
	t.Parallel()
	var c cart.Cart
	if !c.Empty() {
		t.Fatal("new cart not empty")
	}
}
