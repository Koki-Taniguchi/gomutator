package rtsrc

import (
	_ "embed"
	"strings"
)

//go:embed rt.go
var source string

// PackageName is the name of the runtime package written into the target module.
const PackageName = "gomutatorrt"

// Source returns the runtime's source, renamed to PackageName.
func Source() string {
	return strings.Replace(source, "package rtsrc", "package "+PackageName, 1)
}
