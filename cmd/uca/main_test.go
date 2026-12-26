package main

import (
	"os"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func TestApplyEnvDefaults(t *testing.T) {
	t.Setenv("UCA_TIMEOUT", "42s")
	t.Setenv("UCA_CONCURRENCY", "3")
	t.Setenv("UCA_SKIP", "claude,codex")
	t.Setenv("UCA_SERIAL", "1")
	t.Setenv("UCA_SAFE", "yes")

	opts, err := parseFlags([]string{})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if opts.Timeout != 42*time.Second {
		t.Fatalf("Timeout = %v, want 42s from env", opts.Timeout)
	}
	if opts.Concurrency != 3 {
		t.Fatalf("Concurrency = %d, want 3 from env", opts.Concurrency)
	}
	if opts.Skip != "claude,codex" {
		t.Fatalf("Skip = %q, want from env", opts.Skip)
	}
	if !opts.Serial || !opts.Safe {
		t.Fatalf("Serial/Safe not applied from env: %+v", opts)
	}

	// Explicit flags win over the environment.
	opts, err = parseFlags([]string{"--timeout", "5s", "--skip", "amp"})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if opts.Timeout != 5*time.Second {
		t.Fatalf("flag --timeout should override env; got %v", opts.Timeout)
	}
	if opts.Skip != "amp" {
		t.Fatalf("flag --skip should override env; got %q", opts.Skip)
	}
	if !opts.Serial {
		t.Fatalf("UCA_SERIAL should still apply when --serial absent; got %+v", opts)
	}

	// Explicit -p / --parallel must override UCA_SERIAL=1 without failing validation.
	for _, flagArg := range []string{"-p", "--parallel"} {
		opts, err = parseFlags([]string{flagArg})
		if err != nil {
			t.Fatalf("parseFlags(%s): %v", flagArg, err)
		}
		if opts.Serial || !opts.Parallel {
			t.Fatalf("%s should override UCA_SERIAL=1; got %+v", flagArg, opts)
		}
		if err := validateOptions(opts); err != nil {
			t.Fatalf("validateOptions(%s with UCA_SERIAL=1) = %v, want nil", flagArg, err)
		}
	}
}

func TestApplyEnvDefaultsIgnoresInvalid(t *testing.T) {
	t.Setenv("UCA_TIMEOUT", "not-a-duration")
	opts, err := parseFlags([]string{})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if opts.Timeout != 0 {
		t.Fatalf("invalid UCA_TIMEOUT should keep the default 0; got %v", opts.Timeout)
	}
}

func TestValidateOptions(t *testing.T) {
	tests := []struct {
		name    string
		opts    options
		wantErr bool
	}{
		{name: "ok_default", opts: options{}, wantErr: false},
		{name: "ok_serial", opts: options{Serial: true}, wantErr: false},
		{name: "ok_parallel", opts: options{Parallel: true}, wantErr: false},
		{name: "ok_concurrency_zero", opts: options{Concurrency: 0}, wantErr: false},
		{name: "serial_and_parallel", opts: options{Serial: true, Parallel: true}, wantErr: true},
		{name: "negative_concurrency", opts: options{Concurrency: -1}, wantErr: true},
		{name: "negative_timeout", opts: options{Timeout: -time.Second}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateOptions(tt.opts)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateOptions(%#v) err = %v, wantErr %v", tt.opts, err, tt.wantErr)
			}
		})
	}
}

func TestParseFlagsReportsUnknownFlag(t *testing.T) {
	if _, err := parseFlags([]string{"--definitely-not-a-flag"}); err == nil {
		t.Fatal("parseFlags() with unknown flag returned nil error, want error")
	}
	opts, err := parseFlags([]string{"--serial", "-n", "--only", "claude"})
	if err != nil {
		t.Fatalf("parseFlags() valid args err = %v", err)
	}
	if !opts.Serial || !opts.DryRun || opts.Only != "claude" {
		t.Fatalf("parseFlags() parsed = %#v, want Serial/DryRun/Only=claude", opts)
	}
}

func TestParseFlagsRejectsPositionalArgs(t *testing.T) {
	// flag.Parse stops at the first positional, so without an explicit check
	// `uca claude --dry-run` would silently drop BOTH arguments and run a full
	// live update. Positionals must be a hard error.
	if _, err := parseFlags([]string{"claude", "--dry-run"}); err == nil {
		t.Fatal("parseFlags() with positional arg returned nil error, want error")
	}
	if _, err := parseFlags([]string{"--only", "claude", "extra"}); err == nil {
		t.Fatal("parseFlags() with trailing positional returned nil error, want error")
	}
}

func TestJSONWriteFailure(t *testing.T) {
	fakeMachine(t)
	// A read-only stdout makes writes fail without depending on Linux's /dev/full.
	out, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	for _, mode := range []string{"--dry-run", "--check"} {
		for _, skip := range []string{"", "amp"} {
			cmd := ucaCommand("--json --only amp " + mode)
			cmd.Env = append(cmd.Env, "UCA_SKIP="+skip)
			cmd.Stdout = out
			var stderr strings.Builder
			cmd.Stderr = &stderr
			err := cmd.Run()
			if cmd.ProcessState.ExitCode() != 1 || !strings.Contains(stderr.String(), "JSON") {
				t.Errorf("%s skip=%q: JSON write failure should exit 1 with a diagnostic, got %v, stderr %q", mode, skip, err, stderr.String())
			}
		}
	}
}

func TestVersionString(t *testing.T) {
	module := func(version, sum string) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Path: "github.com/chhoumann/uca", Version: version, Sum: sum}}
	}
	for _, tc := range []struct {
		name, release string
		info          *debug.BuildInfo
		want          string
	}{
		{"go install of a release", "dev", module("v0.11.0", "h1:x"), "0.11.0"},
		{"go install of a commit", "dev", module("v0.11.1-0.20261226121737-4945c7d19090", "h1:x"), "0.11.1-0.20261226121737-4945c7d19090"},
		{"checkout of a release tag", "dev", module("v0.11.0", ""), "dev"},
		{"checkout without version control", "dev", module("(devel)", ""), "dev"},
		{"no build info", "dev", nil, "dev"},
		{"release build", "0.11.0", module("v0.11.1-0.20261226121737-4945c7d19090+dirty", ""), "0.11.0"},
		{"release build wins over a download", "0.11.0", module("v0.12.0", "h1:x"), "0.11.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func(old string) { buildVersion = old }(buildVersion)
			buildVersion = tc.release
			if got := versionString(tc.info); got != tc.want {
				t.Fatalf("versionString = %q, want %q", got, tc.want)
			}
		})
	}
}
