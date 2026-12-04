package engine

import (
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Parts of this file are adapted from the Go source
// (cmd/internal/quoted): Copyright 2009 The Go Authors, under the BSD-style
// license in the NOTICE file.

// goTestForwarded are the flags go test gives the test binary, with
// "test." before the name (passFlagToTest in the go command's
// cmd/go/internal/test/flagdefs.go; a flag of GOFLAGS can have the prefix
// already). TestGoTestFlagTables holds them against the toolchain's source.
var goTestForwarded = map[string]bool{
	"artifacts": true, "bench": true, "benchmem": true, "benchtime": true, "blockprofile": true, "blockprofilerate": true,
	"count": true, "coverprofile": true, "cpu": true, "cpuprofile": true, "failfast": true, "fullpath": true, "fuzz": true,
	"fuzzminimizetime": true, "fuzztime": true, "list": true, "memprofile": true, "memprofilerate": true, "mutexprofile": true,
	"mutexprofilefraction": true, "outputdir": true, "parallel": true, "run": true, "short": true, "shuffle": true, "skip": true,
	"timeout": true, "trace": true, "v": true,
}

// goTestOwn are the flags go test keeps for itself, besides the build flags
// (the init of cmd/go/internal/test/testflag.go, and work.AddCoverFlags).
var goTestOwn = map[string]bool{"c": true, "o": true, "exec": true, "json": true, "vet": true, "cover": true, "covermode": true, "coverpkg": true}

// goTestBool are the boolean ones of both: -x is -x=true.
var goTestBool = map[string]bool{"artifacts": true, "benchmem": true, "c": true, "cover": true, "failfast": true, "fullpath": true, "json": true, "short": true, "v": true}

// goTestFlags reads the flags of go test in a GOFLAGS value, as the go
// command does (cmd/internal/quoted.Split; base.SetFromGOFLAGS: each word a
// flag, -x or --x, a boolean with or without a value, the last of a flag
// counts), and returns the arguments a test binary gets from them.
//
// go test applies them when it runs the tests: the engine builds the
// binaries with go test -c, which leaves them out, and starts them itself.
// -v, -short and -parallel go to every run it starts. The build flags are
// the go command's business, as before. A flag the runs cannot follow is an
// error rather than a run that tests something else than go test does:
//
//   - the coverage flags: the go command covers the files as they are in
//     their directory, not the overlay's (cmd/go/internal/work, the cover
//     action's sourceFile), so the binary would hold no mutant, and every
//     one would be reported as not covered; the files the overlay adds are
//     not there at all;
//   - the flags that choose or repeat the tests, shape their output, or end
//     them (-run, -skip, -count but 1, -json, -timeout, -failfast, …): the
//     engine sets those itself for each run.
//
// A flag set to what it is without it (-failfast=false, -run=, -timeout=0,
// -shuffle=off, -count=1) changes nothing. One build flag is refused,
// -overlay: the engine's own, which comes after it in every go command of
// the run, would replace the user's, and the mutants would be judged on
// other sources than go test builds.
func goTestFlags(goflags string) (args []string, err error) {
	words, err := splitQuoted(goflags)
	if err != nil {
		return nil, err
	}
	set := map[string]string{} // by the name without "test."
	var order []string
	for _, w := range words {
		if !strings.HasPrefix(w, "-") {
			continue // the go command rejects it
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(w[1:], "-"), "=")
		if short, ok := strings.CutPrefix(name, "test."); ok && goTestForwarded[short] {
			name = short
		}
		if name == "overlay" {
			return nil, errors.New("-overlay: gomutator builds the packages through an overlay of its own, which takes the place of this one: the runs would not build the sources go test builds; leave it out")
		}
		if !goTestForwarded[name] && !goTestOwn[name] {
			continue // a build flag, or what the go command rejects itself
		}
		if !hasValue {
			if !goTestBool[name] {
				return nil, fmt.Errorf("flag needs an argument: -%s", name)
			}
			value = "true"
		}
		if _, ok := set[name]; !ok {
			order = append(order, name)
		}
		set[name] = value
	}
	for _, name := range order {
		value := set[name]
		on := false
		if goTestBool[name] {
			if on, err = strconv.ParseBool(value); err != nil && (name != "v" || value != "test2json") {
				return nil, fmt.Errorf("invalid boolean value %q for -%s", value, name)
			}
		}
		switch name {
		case "v":
			if value == "test2json" {
				return nil, unfollowed("-v=test2json")
			}
			args = append(args, "-test.v="+strconv.FormatBool(on))
		case "short":
			args = append(args, "-test.short="+strconv.FormatBool(on))
		case "parallel":
			n, ok := flagInt(value)
			if !ok || n < 1 {
				return nil, fmt.Errorf("invalid value %q for -parallel", value)
			}
			args = append(args, "-test.parallel="+strconv.FormatInt(n, 10)) // as go test gives it on: the value, printed
		case "vet": // of go test's own run of go vet, before the tests
		case "cover", "covermode", "coverpkg", "coverprofile": // each of the others sets -cover
			if name != "cover" || on {
				return nil, fmt.Errorf("-%s: with coverage the go command builds the packages from the files in their directories, not from the overlay that holds the mutants: no mutant would be in the binaries; leave the coverage flags out", name)
			}
		default:
			same := value == "" // as without the flag
			switch name {
			case "count":
				n, ok := flagInt(value)
				same = ok && n == 1 // every run is one run of the tests
			case "timeout":
				d, err := time.ParseDuration(value)
				same = err == nil && d == 0
			case "shuffle":
				same = value == "off"
			}
			if goTestBool[name] {
				same = !on
			}
			if !same {
				return nil, unfollowed("-" + name + "=" + value)
			}
		}
	}
	return args, nil
}

// flagInt reads an integer flag as the go command does (package flag's Int:
// strconv.ParseInt with base 0, so 010 is 8, 0x2 is 2 and 1_0 is 10).
func flagInt(value string) (int64, bool) {
	n, err := strconv.ParseInt(value, 0, strconv.IntSize)
	return n, err == nil
}

func unfollowed(flag string) error {
	hint := ""
	if strings.HasPrefix(flag, "-cpu=") {
		hint = "; --test-cpu sets it for the runs"
	}
	return fmt.Errorf("%s is a flag of go test that gomutator, which starts the test binaries itself, does not follow: the tests would not run as go test runs them; leave it out (-v, -short, -parallel and -count=1 are followed%s)", flag, hint)
}

// splitQuoted splits s as the go command splits GOFLAGS
// (cmd/internal/quoted.Split): fields between spaces, a field that starts
// with a quote up to the next such quote, with nothing unescaped.
func splitQuoted(s string) ([]string, error) {
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
	var f []string
	for len(s) > 0 {
		for len(s) > 0 && space(s[0]) {
			s = s[1:]
		}
		if len(s) == 0 {
			break
		}
		if q := s[0]; q == '"' || q == '\'' {
			i := strings.IndexByte(s[1:], q)
			if i < 0 {
				return nil, fmt.Errorf("unterminated %c string", q)
			}
			f = append(f, s[1:1+i])
			s = s[i+2:]
			continue
		}
		i := 0
		for i < len(s) && !space(s[i]) {
			i++
		}
		f = append(f, s[:i])
		s = s[i:]
	}
	return f, nil
}

// setGoTestArgs sets the arguments the runs of the test binaries get from
// GOFLAGS (goTestFlags): the one the tests have in their environment, go
// env's or the --worker-env one that replaces it, as go test would read it
// there. The engine's own (the build's) is checked too: it must build the
// binaries with the mutants. Both are in the cache key (envHash).
func (e *engine) setGoTestArgs() error {
	args, err := goTestFlags(e.goFlags)
	if err != nil {
		return fmt.Errorf("GOFLAGS: %w", err)
	}
	if val, ok := lastWorkerGoFlags(e.cfg.WorkerEnv, runtime.GOOS == "windows"); ok {
		for w := range max(e.cfg.Jobs, 1) {
			of, err := goTestFlags(strings.ReplaceAll(val, "{worker}", strconv.Itoa(w)))
			if err != nil {
				return fmt.Errorf("--worker-env GOFLAGS: %w", err)
			}
			if w > 0 && strings.Join(of, " ") != strings.Join(args, " ") {
				return fmt.Errorf("--worker-env GOFLAGS: the flags of go test must not differ by worker ({worker}): %v, %v", args, of)
			}
			args = of
		}
	}
	e.goTestArgs = args
	return nil
}
