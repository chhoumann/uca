package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/agentspec"
	"github.com/chhoumann/uca/internal/detect"
	"github.com/chhoumann/uca/internal/ui"
	"github.com/chhoumann/uca/internal/vercache"
)

type options struct {
	Parallel bool
	Serial   bool
	Safe     bool
	Timeout  time.Duration
	// Concurrency limits how many update commands are allowed to run at once.
	// 0 means "no limit" (default).
	Concurrency int
	Verbose     bool
	Quiet       bool
	DryRun      bool
	// Force runs every update command even for agents that are provably already
	// at the latest version (normally those are skipped as unchanged).
	Force   bool
	Check   bool
	Explain bool
	JSON    bool
	Only    string
	Skip    string
	Help    bool
	Version bool
}

type result struct {
	Agent     agents.Agent
	Status    agents.Status
	Reason    string
	Before    string
	After     string
	Duration  time.Duration
	Log       string
	UpdateCmd string
	Method    agents.Kind
	Explain   string
	// These describe a failure to a person: the command that failed (UpdateCmd
	// may be the batch it was retried from), the output line that names the
	// problem, and what to do about it. JSON carries the hint in Explain.
	FailedCmd string
	// TargetUnknown marks a dry run whose latest version could not be looked up.
	// After then repeats Before, which JSON has always reported.
	TargetUnknown bool
	Cause         string
	Hint          string
}

// buildVersion is set by release builds (see .goreleaser.yaml).
var buildVersion = "dev"

// versionString is what --version prints. `go install <module>@<version>` cannot
// set buildVersion, but Go records the version it downloaded. A build from a
// checkout can carry a version too, taken from the nearest tag; only a download
// has a checksum.
func versionString(info *debug.BuildInfo) string {
	if buildVersion != "dev" || info == nil || info.Main.Sum == "" {
		return buildVersion
	}
	return strings.TrimPrefix(info.Main.Version, "v")
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opts, err := parseFlags(os.Args[1:])
	if err != nil {
		printUsageError(err)
		os.Exit(2)
	}
	if opts.Help {
		printHelp(os.Stdout, stdoutStyle())
		return
	}
	if opts.Version {
		info, _ := debug.ReadBuildInfo()
		fmt.Fprintln(os.Stdout, versionString(info))
		return
	}
	if err := validateOptions(opts); err != nil {
		printUsageError(err)
		os.Exit(2)
	}

	all, err := loadAgents()
	if err != nil {
		fmt.Fprintf(os.Stderr, "uca: %v\n", err)
		os.Exit(2)
	}
	selected, unknown := filterAgents(all, opts.Only, opts.Skip)
	if len(selected) == 0 {
		// Keep each mode's own JSON schema, and signal a typo'd selection
		// (unknown names) with a non-zero exit so it isn't mistaken for "all
		// healthy".
		switch {
		case opts.JSON && opts.Check:
			printJSONOrExit(buildCheckReport(nil, unknown))
		case opts.JSON:
			printJSONOrExit(buildReport(nil, unknown, opts))
		case len(unknown) > 0:
			fmt.Fprintf(os.Stderr, "uca: %s\n", noSelectionMessage(unknown, all))
		default:
			fmt.Fprintln(os.Stdout, noSelectionMessage(unknown, all))
		}
		if len(unknown) > 0 {
			os.Exit(2)
		}
		return
	}

	runCtx := ctx
	if (opts.Check || opts.DryRun) && opts.Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	env := detect.New(runCtx)
	env.Timeout = opts.Timeout
	// Kick off the detection loaders the selected agents can need (they run
	// concurrently and dedupe with on-demand callers). Without this, the resolver
	// goroutines all walk the managers in the same order and the once-guarded
	// lazy loaders end up executing one after another - detection takes the
	// serial sum of all manager probes instead of the slowest single one.
	env.Prewarm(agentspec.Needs(selected))
	// Start the "latest version" lookups now so the network round-trip overlaps
	// detection instead of following it. Every mode consumes them: dry-run/check
	// and the live UI display them, and the update path uses them to skip
	// commands for agents provably already at latest. Skip when the relevant
	// manager/CLI isn't present so we don't fire unused network requests.
	latestCtx, cancel := env.Limit(runCtx)
	defer cancel()
	if env.HasAnyNodeManager() {
		env.PrefetchLatest(latestCtx, nodePackages(selected))
	}
	if env.CodeCmd() != "" {
		env.PrefetchMarketplaceLatest(latestCtx, extensionIDs(selected))
	}

	verCache = vercache.Open()
	start := time.Now()
	uiEnabled := shouldShowUI(opts)

	if opts.Check {
		var checkResults []checkResult
		check := func() { checkResults = runCheck(runCtx, selected, env) }
		if uiEnabled {
			ui.NewRenderer(os.Stdout).Spin(fmt.Sprintf("checking %d agents", len(selected)), check)
		} else {
			check()
		}
		verCache.Save() // best-effort; a failed save just re-runs version reads next time
		switch {
		case opts.JSON:
			printJSONOrExit(buildCheckReport(checkResults, unknown))
		case uiEnabled:
			newReport(ctx, opts, unknown).check(checkResults)
		default:
			printCheck(checkResults, unknown, opts)
		}
		if ctx.Err() == context.Canceled {
			os.Exit(130)
		}
		if hasOutdated(checkResults) {
			os.Exit(10)
		}
		return
	}

	results := runAll(runCtx, selected, env, opts, uiEnabled)
	verCache.Save() // best-effort; a failed save just re-runs version reads next time

	switch {
	case opts.JSON:
		printJSONOrExit(buildReport(results, unknown, opts))
	case uiEnabled:
		newReport(ctx, opts, unknown).update(results, time.Since(start))
	default:
		printResults(results, opts)
		report{out: os.Stdout, opts: opts}.plainDetails(results)
		printSummary(results, unknown)
	}

	// A user interrupt (Ctrl-C / SIGTERM) exits with the conventional 130 so
	// scripts can distinguish cancellation from an agent-update failure (1).
	if ctx.Err() == context.Canceled {
		os.Exit(130)
	}
	if !opts.DryRun && hasFailures(results) {
		os.Exit(1)
	}
}

func printJSONOrExit(report any) {
	if err := writeJSON(report); err != nil {
		fmt.Fprintf(os.Stderr, "uca: failed to write JSON: %v\n", err)
		os.Exit(1)
	}
}

// flagSet declares every option. Descriptions live in printHelp.
func flagSet(opts *options) *flag.FlagSet {
	fs := flag.NewFlagSet("uca", flag.ContinueOnError)
	// main prints the error; keep the flag package's own dump out of it.
	fs.SetOutput(io.Discard)
	fs.BoolVar(&opts.Parallel, "p", false, "")
	fs.BoolVar(&opts.Parallel, "parallel", false, "")
	fs.BoolVar(&opts.Serial, "serial", false, "")
	fs.BoolVar(&opts.Safe, "safe", false, "")
	fs.DurationVar(&opts.Timeout, "timeout", 0, "")
	fs.IntVar(&opts.Concurrency, "concurrency", 0, "")
	fs.BoolVar(&opts.Verbose, "v", false, "")
	fs.BoolVar(&opts.Verbose, "verbose", false, "")
	fs.BoolVar(&opts.Quiet, "q", false, "")
	fs.BoolVar(&opts.Quiet, "quiet", false, "")
	fs.BoolVar(&opts.DryRun, "n", false, "")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "")
	fs.BoolVar(&opts.Force, "f", false, "")
	fs.BoolVar(&opts.Force, "force", false, "")
	fs.BoolVar(&opts.Check, "check", false, "")
	fs.BoolVar(&opts.Explain, "explain", false, "")
	fs.BoolVar(&opts.JSON, "json", false, "")
	fs.StringVar(&opts.Only, "only", "", "")
	fs.StringVar(&opts.Skip, "skip", "", "")
	fs.BoolVar(&opts.Help, "h", false, "")
	fs.BoolVar(&opts.Help, "help", false, "")
	fs.BoolVar(&opts.Version, "version", false, "")
	return fs
}

func parseFlags(args []string) (options, error) {
	var opts options
	fs := flagSet(&opts)
	if err := fs.Parse(args); err != nil {
		if name, ok := strings.CutPrefix(err.Error(), "flag provided but not defined: -"); ok {
			dashes := "--"
			if len(name) == 1 {
				dashes = "-"
			}
			return opts, fmt.Errorf("unknown option %s%s", dashes, name)
		}
		return opts, err
	}
	if fs.NArg() > 0 {
		// flag.Parse stops at the first positional, so anything after it
		// (including flags) would be silently dropped and the run would proceed
		// with defaults. Fail loudly instead.
		return opts, fmt.Errorf("unexpected argument %q (select agents with --only or --skip)", fs.Arg(0))
	}
	applyEnvDefaults(&opts, fs)
	return opts, nil
}

// applyEnvDefaults seeds options from UCA_* environment variables for any flag
// the user did not pass explicitly, so a persistent default (e.g. always
// --serial, or a standing --skip list) can be set without a shell alias. Flags
// always win over the environment; invalid values are ignored (the built-in
// default stands). Resulting values still go through validateOptions.
func applyEnvDefaults(opts *options, fs *flag.FlagSet) {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	if !set["timeout"] {
		if v := os.Getenv("UCA_TIMEOUT"); v != "" {
			if d, err := time.ParseDuration(v); err == nil {
				opts.Timeout = d
			}
		}
	}
	if !set["concurrency"] {
		if v := os.Getenv("UCA_CONCURRENCY"); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				opts.Concurrency = n
			}
		}
	}
	if !set["only"] {
		if v := os.Getenv("UCA_ONLY"); v != "" {
			opts.Only = v
		}
	}
	if !set["skip"] {
		if v := os.Getenv("UCA_SKIP"); v != "" {
			opts.Skip = v
		}
	}
	if !set["serial"] && !set["p"] && !set["parallel"] && envIsTrue(os.Getenv("UCA_SERIAL")) {
		opts.Serial = true
	}
	if !set["safe"] && envIsTrue(os.Getenv("UCA_SAFE")) {
		opts.Safe = true
	}
}

func envIsTrue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// validateOptions rejects flag combinations that are contradictory or
// nonsensical, so the tool fails fast with a clear message instead of silently
// picking a surprising behavior.
func validateOptions(opts options) error {
	if opts.Serial && opts.Parallel {
		return errors.New("--serial and --parallel are mutually exclusive")
	}
	if opts.Concurrency < 0 {
		return errors.New("--concurrency must be >= 0")
	}
	if opts.Timeout < 0 {
		return errors.New("--timeout must be >= 0")
	}
	return nil
}
