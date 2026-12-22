package main

import (
	"flag"
	"strings"
	"testing"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/runner"
	"github.com/chhoumann/uca/internal/ui"
	"github.com/mattn/go-runewidth"
)

const npmPermissionLog = `npm warn deprecated glob@7.2.3: no longer supported
npm error code EACCES
npm error syscall mkdir
npm error path /usr/local/lib/node_modules/droid
npm error errno -13
npm error Error: EACCES: permission denied, mkdir '/usr/local/lib/node_modules/droid'
npm error     at async mkdir (node:internal/fs/promises:859:10)
npm error A complete log of this run can be found in: ~/.npm/_logs/debug-0.log
`

func TestFailureCause(t *testing.T) {
	for _, tc := range []struct{ name, output, want string }{
		{"npm permission", npmPermissionLog, "Error: EACCES: permission denied, mkdir '/usr/local/lib/node_modules/droid'"},
		{"npm offline", "npm error code ENOTFOUND\nnpm error syscall getaddrinfo\nnpm error network request to https://registry.npmjs.org/x failed, reason: getaddrinfo ENOTFOUND\n", "network request to https://registry.npmjs.org/x failed, reason: getaddrinfo ENOTFOUND"},
		{"npm rename", "npm ERR! code ENOTEMPTY\nnpm ERR! syscall rename\nnpm ERR! ENOTEMPTY: directory not empty, rename 'a' -> 'b'\n", "ENOTEMPTY: directory not empty, rename 'a' -> 'b'"},
		{"native", "Checking for updates\n\x1b[31mFailed to install: disk full\x1b[0m\nbye\n", "Failed to install: disk full"},
		{"no error wording", "step one\nstopped at step two\n\n", "stopped at step two"},
		{"npm warning first", "npm warn cleanup Failed to remove some directories [\nnpm warn cleanup   Error: EPERM: operation not permitted\nnpm WARN old style failed\nnpm error Error: EACCES: permission denied, rename 'a'\n", "Error: EACCES: permission denied, rename 'a'"},
		{"only warnings", "npm warn cleanup Failed to remove x\n", "npm warn cleanup Failed to remove x"},
		{"colored progress", "10%\r99%\r\x1b[31mError: disk full\x1b[0m\n", "Error: disk full"},
		{"words that look like errno codes", "Extracting: amp-2.0.tar.gz\nExecuting: install.sh\nError: disk full\n", "Error: disk full"},
		{"errno code alone", "Extracting: x\nENOSPC: no space left on device, write\nbye\n", "ENOSPC: no space left on device, write"},
		{"silent", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var res result
			setFailureResult(&res, 1, []string{"npm", "install", "-g", "x"}, tc.output, 0)
			if res.Cause != tc.want {
				t.Fatalf("cause = %q, want %q", res.Cause, tc.want)
			}
		})
	}
}

func TestTimeoutCause(t *testing.T) {
	for output, want := range map[string]string{
		"Checking for updates\nDownloading\n":         "",
		"Error: proxy refused connection\nretrying\n": "Error: proxy refused connection",
	} {
		var res result
		setFailureResult(&res, runner.ExitCodeTimeout, []string{"amp", "update"}, output, time.Minute)
		if res.Cause != want {
			t.Errorf("cause after %q = %q, want %q", output, res.Cause, want)
		}
	}
}

func failedResult() result {
	res := result{Agent: agents.Agent{Name: "droid"}, Before: "1.38.2", After: "1.38.2", Log: npmPermissionLog, UpdateCmd: "npm install -g @openai/codex@latest droid@latest"}
	setFailureResult(&res, 243, []string{"npm", "install", "-g", "droid@latest"}, npmPermissionLog, 0)
	return res
}

func TestReportSummarizesFailure(t *testing.T) {
	var b strings.Builder
	r := report{out: &b, style: ui.Style{Unicode: true}, width: 80}
	r.update([]result{
		{Agent: agents.Agent{Name: "claude"}, Status: agents.StatusUpdated, Before: "1.0.0", After: "1.1.0"},
		failedResult(),
		{Agent: agents.Agent{Name: "pi"}, Status: agents.StatusSkipped, Reason: agents.ReasonMissing},
	}, 4*time.Second)
	want := `
✗ droid failed: permission
  cause    Error: EACCES: permission denied, mkdir
           '/usr/local/lib/node_modules/droid'
  hint     make the install directory writable by your user, or reinstall the
           agent without sudo
  command  npm install -g droid@latest
  details  uca -v --only droid

1 updated, 1 failed in 4.0s
not installed: pi
`
	if b.String() != want {
		t.Fatalf("report =\n%s\nwant\n%s", b.String(), want)
	}
}

func TestReportVerboseLogs(t *testing.T) {
	var b strings.Builder
	report{out: &b, width: 80, opts: options{Verbose: true}}.logs([]result{
		{Agent: agents.Agent{Name: "claude"}, Status: agents.StatusUnchanged, Log: "\x1b[32malready\rup to date\x1b[0m\n"},
		{Agent: agents.Agent{Name: "codex"}, Status: agents.StatusUnchanged},
		{Agent: agents.Agent{Name: "one"}, Status: agents.StatusUpdated, UpdateCmd: "batch"},
		{Agent: agents.Agent{Name: "two"}, Status: agents.StatusUpdated, UpdateCmd: "batch"},
	})
	want := "==> claude\nalready\nup to date\n\n==> one, two\n(no output)\n\n"
	if b.String() != want {
		t.Fatalf("logs = %q, want %q", b.String(), want)
	}
}

func TestReportExplainMergesPlanIntoEachAgent(t *testing.T) {
	var b strings.Builder
	report{out: &b, width: 80, opts: options{DryRun: true, Explain: true}}.update([]result{
		{Agent: agents.Agent{Name: "codex"}, Method: agents.KindNpm, Status: agents.StatusDryRun, UpdateCmd: "npm install -g a b", Explain: "npm has codex"},
		{Agent: agents.Agent{Name: "pi"}, Method: agents.KindNpm, Status: agents.StatusDryRun, UpdateCmd: "npm install -g a b", Explain: "npm has pi"},
	}, time.Second)
	want := `
How each agent was found
  codex  npm  npm has codex
              $ npm install -g a b
  pi     npm  npm has pi
              (same command as codex)

2 planned; nothing was run
`
	if b.String() != want {
		t.Fatalf("report =\n%s\nwant\n%s", b.String(), want)
	}
}

func TestReportInterruptedHasNoFailureBlocks(t *testing.T) {
	var b strings.Builder
	report{out: &b, width: 80, interrupted: true}.update([]result{
		{Agent: agents.Agent{Name: "claude"}, Status: agents.StatusFailed, Reason: agents.ReasonCanceled},
	}, 1500*time.Millisecond)
	if b.String() != "\nInterrupted: 1 canceled in 1.5s\n" {
		t.Fatalf("report = %q", b.String())
	}
}

func TestReportDryRunListsCommands(t *testing.T) {
	batch := "npm install -g @openai/codex@latest opencode-ai@latest"
	results := []result{
		{Agent: agents.Agent{Name: "claude"}, Status: agents.StatusDryRun, UpdateCmd: "claude update"},
		{Agent: agents.Agent{Name: "codex"}, Status: agents.StatusDryRun, UpdateCmd: batch},
		{Agent: agents.Agent{Name: "opencode"}, Status: agents.StatusDryRun, UpdateCmd: batch},
	}
	for width, commands := range map[int]string{
		80: "  claude           claude update\n  codex, opencode  " + batch + "\n",
		60: "  # claude\n  claude update\n  # codex, opencode\n  " + batch + "\n",
	} {
		var b strings.Builder
		report{out: &b, width: width, opts: options{DryRun: true}}.update(results, time.Second)
		if want := "\nWould run\n" + commands + "\n3 planned; nothing was run\n"; b.String() != want {
			t.Errorf("report at width %d =\n%s\nwant\n%s", width, b.String(), want)
		}
	}
}

func TestReportCheck(t *testing.T) {
	var b strings.Builder
	report{out: &b, style: ui.Style{Unicode: true}, width: 80, opts: options{Explain: true}}.check([]checkResult{
		{Agent: agents.Agent{Name: "codex"}, Method: agents.KindNpm, State: checkOutdated, Current: "codex-cli 0.178.1", Latest: "0.179.0", Explain: "npm global bin has codex"},
		{Agent: agents.Agent{Name: "claude"}, Method: agents.KindNative, State: checkUnknown, Current: "2.1.353 (Claude Code)", Explain: "binary claude found"},
		{Agent: agents.Agent{Name: "pi"}, State: checkMissing, Reason: agents.ReasonMissing, Explain: "no supported binary"},
		{Agent: agents.Agent{Name: "omp"}, State: checkMissing, Reason: agents.ReasonManualInstall, Explain: "binary found"},
	})
	want := `↑ codex   outdated    0.178.1 -> 0.179.0
? claude  unknown     2.1.353
○ omp     manual        no supported updater found

How each agent was found
  codex   npm     npm global bin has codex
  claude  native  binary claude found
  pi              no supported binary
  omp             binary found

1 outdated, 1 unknown, 1 manual
unknown: latest version not available; uca still runs the updater
not installed: pi
`
	if b.String() != want {
		t.Fatalf("report =\n%s\nwant\n%s", b.String(), want)
	}
}

func TestHelpFits80ColumnsAndCoversEveryFlag(t *testing.T) {
	var b strings.Builder
	printHelp(&b, ui.Style{})
	help := b.String()
	for line := range strings.Lines(help) {
		if w := runewidth.StringWidth(strings.TrimRight(line, "\n")); w > helpWidth {
			t.Errorf("help line is %d cells wide: %q", w, line)
		}
	}
	var opts options
	flagSet(&opts).VisitAll(func(f *flag.Flag) {
		name := " --" + f.Name
		if len(f.Name) == 1 {
			name = "-" + f.Name + ", --"
		}
		if !strings.Contains(help, name) {
			t.Errorf("help does not mention %s", name)
		}
	})
	for _, a := range agents.Default() {
		if !strings.Contains(help, a.Name) {
			t.Errorf("help does not mention agent %s", a.Name)
		}
	}
}

func TestReadmeOptionsMatchHelp(t *testing.T) {
	var b strings.Builder
	printHelp(&b, ui.Style{})
	_, options, _ := strings.Cut(b.String(), "\nPreview\n")
	options, _, _ = strings.Cut(options, "\n\nExamples\n")
	if readme := string(mustRead(t, "../../README.md")); !strings.Contains(readme, options) {
		t.Fatalf("the options in README.md are out of date; copy them from uca --help:\n%s", options)
	}
}
