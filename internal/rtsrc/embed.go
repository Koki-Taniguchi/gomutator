package rtsrc

import (
	_ "embed"
	"strings"
)

//go:embed rt.go
var source string

// PackageName is the name of the runtime package written into the target module.
const PackageName = "gomutatorrt"

// Source returns the runtime's source, renamed to PackageName, with the init
// that sets it up from the environment.
func Source() string {
	return strings.Replace(source, "package rtsrc", "package "+PackageName, 1) + "\nfunc init() { configure() }\n"
}
