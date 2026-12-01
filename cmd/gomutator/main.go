// Command gomutator runs mutation testing on a Go module.
//
//	gomutator [flags] [packages]
//
// See the README for how it works and what the reports mean.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/Koki-Taniguchi/gomutator/internal/engine"
	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/report"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(s string) error { *m = append(*m, s); return nil }

const (
	exitOK       = 0
	exitError    = 1
	exitGate     = 2
	exitBaseline = 4
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	fs := flag.NewFlagSet("gomutator", flag.ContinueOnError)
	var cfg engine.Config
	var reporters, only, serial, serialOn, workerEnv, arid, exclude multi
	var reportDir string
	var failOnSurvived, quiet bool
	var minScore float64
	fs.StringVar(&cfg.Dir, "C", "", "run in `dir` (inside the module)")
	fs.IntVar(&cfg.Jobs, "j", 0, "parallel mutant runs (default GOMAXPROCS)")
	fs.StringVar(&cfg.Since, "since", "", "run and report only the mutants in git diff `ref`")
	fs.Var(&only, "only", "run and report only this mutant `id` (repeatable; a unique prefix is enough)")
	fs.Var(&reporters, "reporter", "text, json (mutation.json, mutation-testing-elements schema v2) or agent (JSON on stdout); repeatable")
	fs.StringVar(&reportDir, "report-dir", "", "directory for mutation.json (default <cache-dir>/report)")
	fs.StringVar(&cfg.CacheDir, "cache-dir", "", "cache `dir` (default <module root>/.gomutator)")
	fs.Var(&serial, "serial", "never run this package's tests for two mutants at once: import path `pattern` (path/..., ./rel/..., glob) or all; repeatable")
	fs.Var(&serialOn, "serial-on", "like -serial, but only for runs whose tests call into packages matching `pattern` (probed, not mutated); repeatable")
	fs.Var(&workerEnv, "worker-env", "set `NAME=VALUE` for test runs, with {worker} in VALUE replaced by the worker number (e.g. TEST_DB_SUFFIX=_w{worker}); repeatable")
	fs.StringVar(&cfg.Tags, "tags", "", "build tags")
	fs.BoolVar(&cfg.Short, "short", false, "run the tests with -test.short: what they skip under go test -short kills no mutant")
	fs.Var(&arid, "arid-callee", "treat calls to this `pattern` (pkg/path.Func, pkg/path.Type.Method, pkg/path.*) as logging; repeatable")
	fs.Var(&exclude, "exclude-mutator", "skip this mutator `name`; repeatable")
	fs.BoolVar(&cfg.NoCache, "no-cache", false, "ignore cached results")
	fs.StringVar(&cfg.CacheKey, "cache-key", "", "mixed into the cache key: name what the tests depend on besides files (e.g. an environment)")
	fs.BoolVar(&failOnSurvived, "fail-on-survived", false, "exit 2 when a mutant in scope is not detected")
	fs.Float64Var(&minScore, "min-score", 0, "exit 2 when the score of the mutants in scope is below this `percentage`")
	fs.BoolVar(&quiet, "q", false, "no progress on stderr")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(fs.Output(), "usage: gomutator [flags] [packages]\n\nflags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	cfg.Patterns = fs.Args()
	cfg.Only, cfg.Serial, cfg.SerialOn, cfg.WorkerEnv, cfg.AridCallees, cfg.ExcludeMutators = only, serial, serialOn, workerEnv, arid, exclude
	for _, m := range exclude {
		if !slices.Contains(instrument.Mutators, m) {
			fmt.Fprintf(os.Stderr, "gomutator: -exclude-mutator %q: no such mutator (%s)\n", m, strings.Join(instrument.Mutators, ", "))
			return exitError
		}
	}
	for _, kv := range workerEnv {
		if !strings.Contains(kv, "=") {
			fmt.Fprintf(os.Stderr, "gomutator: -worker-env %q: want NAME=VALUE\n", kv)
			return exitError
		}
	}
	if !quiet {
		cfg.Log = os.Stderr
	}
	if len(reporters) == 0 {
		reporters = multi{"text"}
	}
	for _, r := range reporters {
		if r != "text" && r != "json" && r != "agent" {
			fmt.Fprintf(os.Stderr, "gomutator: unknown reporter %q\n", r)
			return exitError
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := engine.Run(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gomutator: %v\n", err)
		if strings.Contains(err.Error(), engine.ErrBaseline.Error()) {
			return exitBaseline
		}
		return exitError
	}
	for _, r := range reporters {
		switch r {
		case "text":
			out := os.Stdout
			for _, x := range reporters {
				if x == "agent" {
					out = os.Stderr
				}
			}
			if err := report.Text(out, res); err != nil {
				fmt.Fprintf(os.Stderr, "gomutator: %v\n", err)
				return exitError
			}
		case "json":
			dir := reportDir
			if dir == "" {
				cache := cfg.CacheDir
				if cache == "" {
					cache = filepath.Join(res.Root, ".gomutator")
				}
				dir = filepath.Join(cache, "report")
			}
			path, err := report.MTE(dir, res)
			if err != nil {
				fmt.Fprintf(os.Stderr, "gomutator: %v\n", err)
				return exitError
			}
			fmt.Fprintf(os.Stderr, "gomutator: wrote %s\n", path)
		case "agent":
			if err := report.Agent(os.Stdout, res); err != nil {
				fmt.Fprintf(os.Stderr, "gomutator: %v\n", err)
				return exitError
			}
		}
	}
	c := report.Count(res)
	if failOnSurvived && c.NotDetected+c.NotInfected+c.NotReached > 0 {
		return exitGate
	}
	if minScore > 0 && c.Score < minScore {
		fmt.Fprintf(os.Stderr, "gomutator: score %.1f%% is below -min-score %.1f%%\n", c.Score, minScore)
		return exitGate
	}
	return exitOK
}
