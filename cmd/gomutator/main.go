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
	"io"
	"math/big"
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

func main() {
	if needReaperChild(os.Getpid(), isSubreaper(), os.Getenv(reaperChildEnv) != "") {
		os.Exit(runAsReaperChild(os.Args[1:]))
	}
	os.Exit(run(os.Args[1:]))
}

// runEngine is engine.Run; the tests replace it.
var runEngine = engine.Run

func run(args []string) int {
	cfg, opts, code, ok := parseArgs(args, os.Stderr)
	if !ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The reports are written while the run holds its cache, where
	// mutation.json goes by default: another run cannot replace it.
	cfg.Report = func(res *engine.Result) error { return writeReports(res, cfg.CacheDir, opts) }
	res, err := runEngine(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gomutator: %v\n", err)
		if errors.Is(err, engine.ErrBaseline) { // not a report's error that names it
			return exitBaseline
		}
		return exitError
	}
	code, msg := gate(report.Count(res), opts)
	if msg != "" {
		fmt.Fprintf(os.Stderr, "gomutator: %s\n", msg)
	}
	return code
}

// reporterNames are the reports -reporter takes.
var reporterNames = []string{"text", "json", "agent"}

// writeReports writes the reports the command line asks for (opts).
func writeReports(res *engine.Result, cacheDir string, opts options) error {
	for _, r := range opts.reporters {
		switch r {
		case "text":
			out := os.Stdout
			if slices.Contains(opts.reporters, "agent") {
				out = os.Stderr // the agent's JSON takes stdout
			}
			if err := report.Text(out, res); err != nil {
				return err
			}
		case "json":
			path, err := report.MTE(jsonDir(opts.reportDir, cacheDir, res.Root), res)
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "gomutator: wrote %s\n", path)
		case "agent":
			if err := report.Agent(os.Stdout, res); err != nil {
				return err
			}
		}
	}
	return nil
}

// options is what the command line asks for besides the engine's
// configuration.
type options struct {
	reporters      []string
	reportDir      string
	failOnSurvived bool
	minScore       percent
}

// parseArgs reads the command line. When it returns ok false, the command
// is done with exit code code: -h, or an error it reported on stderr.
func parseArgs(args []string, stderr io.Writer) (cfg engine.Config, opts options, code int, ok bool) {
	fs := flag.NewFlagSet("gomutator", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var reporters, only, serial, serialOn, workerEnv, arid, exclude multi
	var quiet bool
	fs.StringVar(&cfg.Dir, "C", "", "run in `dir` (inside the module)")
	fs.IntVar(&cfg.Jobs, "j", 0, "parallel mutant runs (default GOMAXPROCS)")
	fs.IntVar(&cfg.TestCPU, "test-cpu", 0, "CPUs (GOMAXPROCS, -test.cpu) of each test process, the dry run's too (default all): with -j, at most j × `n` busy")
	fs.StringVar(&cfg.Since, "since", "", "run and report only the mutants in git diff `ref`")
	var shard string
	fs.StringVar(&shard, "shard", "", "run and report only part `k/n` of the mutants (1 <= k <= n; split by mutant id), as one of n CI jobs")
	fs.Var(&only, "only", "run and report only this mutant `id` (repeatable; a unique prefix is enough)")
	fs.Var(&reporters, "reporter", "text, json (mutation.json, mutation-testing-elements schema v2) or agent (JSON on stdout); repeatable")
	fs.StringVar(&opts.reportDir, "report-dir", "", "directory for mutation.json (default <cache-dir>/report)")
	fs.StringVar(&cfg.CacheDir, "cache-dir", "", "cache `dir` (default <module root>/.gomutator)")
	fs.Var(&serial, "serial", "never run this package's tests for two mutants at once: import path `pattern` (path/..., ./rel/..., glob) or all; repeatable")
	fs.Var(&serialOn, "serial-on", "like -serial, but only for runs whose tests call into packages matching `pattern` (probed, not mutated); repeatable")
	fs.Var(&workerEnv, "worker-env", "set `NAME=VALUE` for test runs, with {worker} in VALUE replaced by the worker number (e.g. TEST_DB_SUFFIX=_w{worker}); repeatable")
	fs.StringVar(&cfg.Tags, "tags", "", "build tags")
	fs.BoolVar(&cfg.Short, "short", false, "run the tests with -test.short: what they skip under go test -short kills no mutant")
	fs.Var(&arid, "arid-callee", "treat calls to this `pattern` (pkg/path.Func, pkg/path.Type.Method, pkg/path.*) as logging; repeatable")
	fs.Var(&exclude, "exclude-mutator", "skip this mutator `name`; repeatable")
	fs.BoolVar(&cfg.MutateNoise, "mutate-noise", false, "also mutate what is left out as noise: logging (but for -arid-callee), error and panic messages and usage texts, literals beside an error that is not nil")
	fs.BoolVar(&cfg.NoCache, "no-cache", false, "ignore cached results")
	fs.StringVar(&cfg.CacheKey, "cache-key", "", "mixed into the cache key: name what the tests depend on besides files (e.g. an environment)")
	fs.BoolVar(&opts.failOnSurvived, "fail-on-survived", false, "exit 2 when a mutant in scope is not detected")
	fs.Var(&opts.minScore, "min-score", "exit 2 when the score of the mutants in scope is below this `percentage`")
	fs.BoolVar(&quiet, "q", false, "no progress on stderr")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(fs.Output(), "usage: gomutator [flags] [packages]\n\nflags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return cfg, opts, exitOK, false
		}
		return cfg, opts, exitError, false
	}
	cfg.Patterns = fs.Args()
	if shard != "" {
		// What Sscanf cannot read does not print back the same.
		_, _ = fmt.Sscanf(shard, "%d/%d", &cfg.Shard, &cfg.Shards)
		if cfg.Shard < 1 || cfg.Shard > cfg.Shards || fmt.Sprintf("%d/%d", cfg.Shard, cfg.Shards) != shard {
			_, _ = fmt.Fprintf(stderr, "gomutator: -shard %q: want k/n with 1 <= k <= n\n", shard)
			return cfg, opts, exitError, false
		}
	}
	cfg.Only, cfg.Serial, cfg.SerialOn, cfg.WorkerEnv, cfg.AridCallees, cfg.ExcludeMutators = only, serial, serialOn, workerEnv, arid, exclude
	for _, m := range exclude {
		if !slices.Contains(instrument.Mutators, m) {
			_, _ = fmt.Fprintf(stderr, "gomutator: -exclude-mutator %q: no such mutator (%s)\n", m, strings.Join(instrument.Mutators, ", "))
			return cfg, opts, exitError, false
		}
	}
	for _, kv := range workerEnv {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			_, _ = fmt.Fprintf(stderr, "gomutator: -worker-env %q: want NAME=VALUE\n", kv)
			return cfg, opts, exitError, false
		}
		if engine.IsReservedWorkerEnv(name) {
			_, _ = fmt.Fprintf(stderr, "gomutator: -worker-env %q: GOMUTATOR_* variables are reserved for gomutator\n", kv)
			return cfg, opts, exitError, false
		}
	}
	if !quiet {
		cfg.Log = stderr
	}
	opts.reporters = reporters
	if len(reporters) == 0 {
		opts.reporters = []string{"text"}
	}
	for _, r := range opts.reporters {
		if !slices.Contains(reporterNames, r) {
			_, _ = fmt.Fprintf(stderr, "gomutator: unknown reporter %q\n", r)
			return cfg, opts, exitError, false
		}
	}
	return cfg, opts, exitOK, true
}

// jsonDir returns the directory of mutation.json: -report-dir, or the report
// directory of the cache (by default .gomutator at the module root).
func jsonDir(reportDir, cacheDir, root string) string {
	if reportDir != "" {
		return reportDir
	}
	if cacheDir == "" {
		cacheDir = filepath.Join(root, ".gomutator")
	}
	return filepath.Join(cacheDir, "report")
}

// gate returns the exit code the gates give the counts of the mutants in
// scope, and what to say when the score is below -min-score. The score is
// compared unrounded; no valid mutant in scope passes.
func gate(c report.Counts, opts options) (int, string) {
	survived := c.NotDetected + c.NotInfected + c.NotReached
	if opts.failOnSurvived && survived > 0 {
		return exitGate, ""
	}
	detected := c.Killed + c.Timeout
	// The threshold as the decimal written (64.4 is 644/10, not the float
	// a little above it), against the exact ratio.
	if valid := detected + survived; opts.minScore.rat != nil && valid > 0 && big.NewRat(int64(detected)*100, int64(valid)).Cmp(opts.minScore.rat) < 0 {
		return exitGate, fmt.Sprintf("score %.1f%% (%d of %d detected) is below -min-score %s%%", c.Score, detected, valid, opts.minScore.text)
	}
	return exitOK, ""
}

// percent is a --min-score: the decimal as written, exactly; none when not
// given.
type percent struct {
	text string
	rat  *big.Rat
}

func (p *percent) String() string { return p.text }

func (p *percent) Set(s string) error {
	// Digits with a point at most: SetString would also read a fraction, an
	// exponent and the prefixes of other bases (010/2 is 4). It fails on
	// a million digits after the point.
	if digits := strings.Replace(s, ".", "", 1); digits == "" || strings.Trim(digits, "0123456789") != "" {
		return errors.New("not a decimal number")
	}
	r, ok := new(big.Rat).SetString(s) // after the check: an exponent costs it a while
	if !ok {
		return errors.New("not a decimal number")
	}
	p.text, p.rat = s, r
	return nil
}
