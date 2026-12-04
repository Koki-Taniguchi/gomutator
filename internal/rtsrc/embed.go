package rtsrc

import (
	_ "embed"
	"strconv"
	"strings"
)

//go:embed rt.go
var source string

//go:embed host/host.go
var hostSource string

//go:embed host/kids_unix.go
var hostKidsUnix string

//go:embed host/kids_waitid.go
var hostKidsWaitid string

//go:embed host/kids_nowaitid.go
var hostKidsNoWaitid string

//go:embed host/kids_other.go
var hostKidsOther string

// PackageName is the name of the runtime package written into the target module.
const PackageName = "gomutatorrt"

// HostName is the name of the host package, written into the directory of a
// tested package or beside it.
const HostName = "gomutatorhost"

// hostImport is how the host's source imports this package.
const hostImport = "github.com/Koki-Taniguchi/gomutator/internal/rtsrc"

// Source returns the runtime's source, renamed to PackageName.
func Source() string {
	return strings.Replace(source, "\npackage rtsrc\n", "\npackage "+PackageName+"\n", 1)
}

// SourceFor returns Source with the file a process started without the
// run's variables complains to (rt.go, complaints): the same for every run
// of a cache, so that the packages are not built again.
func SourceFor(complaints string) string {
	return strings.Replace(Source(), "\nvar complaints = \"\"\n", "\nvar complaints = "+strconv.Quote(complaints)+"\n", 1)
}

// HostSource returns the host's source, renamed to HostName, importing the
// runtime at rtImport, with the init that connects it to the runtime. Only
// that copy does as it starts: the host package of this module, which the
// tests of the engine link, keeps out of their binaries' records.
func HostSource(rtImport string) string {
	s := strings.Replace(hostSource, "\npackage host\n", "\npackage "+HostName+"\n", 1)
	s = strings.Replace(s, `"`+hostImport+`"`, `"`+rtImport+`"`, 1)
	return s + "\nfunc init() { install() }\n"
}

// HostFiles returns the host's files by their names: HostSource, and the
// files that are for some systems only.
func HostFiles(rtImport string) map[string]string {
	rename := func(s string) string {
		return strings.Replace(s, "\npackage host\n", "\npackage "+HostName+"\n", 1)
	}
	return map[string]string{"host.go": HostSource(rtImport), "kids_unix.go": rename(hostKidsUnix), "kids_waitid.go": rename(hostKidsWaitid),
		"kids_nowaitid.go": rename(hostKidsNoWaitid), "kids_other.go": rename(hostKidsOther)}
}

// HostImports are the packages the host imports besides the runtime: what a
// package that imports the host must import already, directly or not, for
// the import to change nothing in the order of the initialization.
var HostImports = []string{"errors", "io", "os", "reflect", "runtime", "slices", "strconv", "sync", "sync/atomic", "syscall", "time", "unsafe"}
