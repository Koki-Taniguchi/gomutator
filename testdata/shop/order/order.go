// Package order holds code whose evaluation order instrumentation must keep.
package order

import (
	_ "embed"
	"runtime"
	"strings"
	"sync"
)

// Counter counts calls.
type Counter struct {
	mu sync.Mutex
	n  int
}

// Next increments the counter and returns its new value as a string.
func (c *Counter) Next() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return "x"
}

// N returns the count.
func (c *Counter) N() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// Ok increments the counter and returns true.
func (c *Counter) Ok() bool {
	c.Next()
	return true
}

// DeferArg evaluates a deferred call's argument when the defer statement
// runs, and reports the count seen right after it.
func DeferArg(c *Counter) int {
	defer strings.ToUpper(c.Next())
	return c.N()
}

// GoArg evaluates a go statement's argument in the calling goroutine.
func GoArg(c *Counter) int {
	go strings.ToUpper(c.Next())
	return c.N()
}

// Both calls c.Ok only when on.
func Both(on bool, c *Counter) bool {
	return on && c.Ok()
}

// Branch calls c.Ok to decide.
func Branch(c *Counter) int {
	if c.Ok() {
		return 1
	}
	return 0
}

// Trim trims a prefix computed by c.
func Trim(s string, c *Counter) string {
	return strings.TrimPrefix(s, c.Next())
}

// Sum is written over two lines.
func Sum(a, b int) int {
	return a +
		b
}

// Line returns the line it is called on.
func Line() int {
	_, _, line, _ := runtime.Caller(0)
	return line
}

//go:embed greeting.txt
var greeting string

// Greeting returns the embedded greeting.
func Greeting() string {
	if strings.HasPrefix(greeting, "hello") {
		return "en"
	}
	return "other"
}
