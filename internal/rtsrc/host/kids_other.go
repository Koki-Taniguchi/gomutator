//go:build !unix

package host

// usage is, on the systems that tell (kids_unix.go), what the processes this
// one started have used; here nothing tells, and the engine has the test
// log alone to see a process started.
type usage struct{}

var childUsage = func() usage { return usage{} }
