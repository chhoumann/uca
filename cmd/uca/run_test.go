package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/vercache"
)

func TestRunAllDryRunCursorUsesSelectedVersionCommand(t *testing.T) {
	cursor := defaultAgent(t, "cursor")
	withFakeCommands(t, map[string]fakeCommand{
		"agent": {help: "Usage: agent\nStart the Cursor Agent", version: "2026.6.15"},
	})

	results := runAllWithEvents(context.Background(), []agents.Agent{cursor}, newTestEnv(), options{DryRun: true}, nil)
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	if results[0].Agent.Name != "cursor" {
		t.Fatalf("Agent.Name = %q, want cursor", results[0].Agent.Name)
	}
	if results[0].UpdateCmd != "agent update" {
		t.Fatalf("UpdateCmd = %q, want %q", results[0].UpdateCmd, "agent update")
	}
	if results[0].Before != "2026.6.15" || results[0].After != "2026.6.15" {
		t.Fatalf("Before/After = %q/%q, want selected agent version", results[0].Before, results[0].After)
	}
}

func TestRunAllDryRunAntigravityUsesAgy(t *testing.T) {
	antigravity := defaultAgent(t, "antigravity")
	withFakeCommands(t, map[string]fakeCommand{
		"agy": {version: "1.4.2"},
	})

	results := runAllWithEvents(context.Background(), []agents.Agent{antigravity}, newTestEnv(), options{DryRun: true}, nil)
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	if results[0].UpdateCmd != "agy update" {
		t.Fatalf("UpdateCmd = %q, want %q", results[0].UpdateCmd, "agy update")
	}
	if results[0].Before != "1.4.2" || results[0].After != "1.4.2" {
		t.Fatalf("Before/After = %q/%q, want 1.4.2", results[0].Before, results[0].After)
	}
}

func TestRunAllMuseUpdatesDetectedCustomInstallation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Muse launcher is only available on macOS and Linux")
	}
	installDir := filepath.Join(t.TempDir(), "custom-muse-bin")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(installDir, ".muse-version")
	if err := os.WriteFile(state, []byte("0.1.0-R708.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeExec(t, installDir, "muse", `#!/bin/sh
set -eu
dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
state="$dir/.muse-version"
if [ "${MUSE_SYNC_UPDATE:-0}" = 1 ]; then
  printf '%s\n' '0.1.0-R709.1' > "$state"
fi
if [ "${1:-}" = "--version" ]; then
  printf 'Muse Code 0.1.0 (%s)\n' "$(cat "$state")"
fi
`)
	originalPath := os.Getenv("PATH")
	t.Setenv("PATH", installDir+string(os.PathListSeparator)+originalPath)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("UCA_NO_VERSION_CACHE", "")
	previousCache := verCache
	verCache = vercache.Open()
	t.Cleanup(func() { verCache = previousCache })

	results := runAllWithEvents(context.Background(), []agents.Agent{defaultAgent(t, "muse")}, newTestEnv(), options{}, nil)
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	res := results[0]
	if res.Status != agents.StatusUpdated {
		t.Fatalf("status = %q, want updated", res.Status)
	}
	if res.Before != "Muse Code 0.1.0 (0.1.0-R708.1)" || res.After != "Muse Code 0.1.0 (0.1.0-R709.1)" {
		t.Fatalf("Before/After = %q/%q, want Muse release change", res.Before, res.After)
	}
	if got := strings.TrimSpace(string(mustRead(t, state))); got != "0.1.0-R709.1" {
		t.Fatalf("active Muse state = %q, want 0.1.0-R709.1", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "muse")); !os.IsNotExist(err) {
		t.Fatalf("update created a second default Muse installation: %v", err)
	}
}

func TestEffectiveConcurrencyNonPositive(t *testing.T) {
	// --safe must win over a non-positive --concurrency rather than being
	// silently overridden into unlimited.
	if got := effectiveConcurrency(options{Safe: true, Concurrency: -1}, 8); got != 1 {
		t.Fatalf("safe + negative concurrency = %d, want 1", got)
	}
	if got := effectiveConcurrency(options{Concurrency: -5}, 6); got != 6 {
		t.Fatalf("negative concurrency (no safe) = %d, want numTasks 6", got)
	}
}

func TestEffectiveConcurrency(t *testing.T) {
	tests := []struct {
		name  string
		opts  options
		tasks int
		want  int
	}{
		{name: "serial", opts: options{Serial: true}, tasks: 10, want: 1},
		{name: "safe_default", opts: options{Safe: true}, tasks: 10, want: 1},
		{name: "safe_override", opts: options{Safe: true, Concurrency: 3}, tasks: 10, want: 3},
		{name: "explicit_concurrency", opts: options{Concurrency: 2}, tasks: 10, want: 2},
		{name: "default_unlimited", opts: options{}, tasks: 7, want: 7},
		{name: "no_tasks", opts: options{}, tasks: 0, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := effectiveConcurrency(tt.opts, tt.tasks); got != tt.want {
				t.Fatalf("effectiveConcurrency() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestRunAllWithEventsBatchesNodeUpdates(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "npm-calls.txt")
	env := nodeIntegrationEnv(t, map[string]string{
		"npm": fakeNpm(record, []string{"pkg-one", "pkg-two"}, false, ""),
		"one": "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
		"two": "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
	})

	results := runAllWithEvents(context.Background(), nodeTestAgents(), env, options{}, nil)

	data, _ := os.ReadFile(record)
	calls := strings.TrimSpace(string(data))
	if calls == "" {
		t.Fatal("npm install was never invoked")
	}
	if strings.Contains(calls, "\n") {
		t.Fatalf("expected ONE batched npm call, got:\n%s", calls)
	}
	if calls != "install -g pkg-one@latest pkg-two@latest" {
		t.Fatalf("batch call = %q", calls)
	}
	for _, res := range results {
		if res.Status != agents.StatusUnchanged {
			t.Fatalf("%s status = %q, want unchanged", res.Agent.Name, res.Status)
		}
	}
}

func TestRunAllPinnedAgentViaBinDirFallbackStaysPinned(t *testing.T) {
	// A pinned node agent whose binary PATH-resolves outside the manager's
	// global bin dir (e.g. a shim earlier in PATH) is detected via the bin-dir
	// containment fallback. It must keep its pin and run as its own command,
	// not join the @latest batch.
	dir := t.TempDir()
	globalBin := filepath.Join(dir, "npm-global", "bin")
	if err := os.MkdirAll(globalBin, 0o755); err != nil {
		t.Fatalf("mkdir global bin: %v", err)
	}
	writeExec(t, globalBin, "one", "#!/bin/sh\n")
	record := filepath.Join(dir, "npm-calls.txt")
	env := nodeIntegrationEnv(t, map[string]string{
		"npm": fakeNpmWithBinDir(record, globalBin, []string{"pkg-two"}, false, ""),
		"one": "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
		"two": "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
	})

	list := []agents.Agent{
		{Name: "one", Binary: "one", VersionCmd: []string{"one", "--version"}, Strategies: []agents.UpdateStrategy{{Kind: agents.KindNpm, Package: "pkg-one", Version: "1.2.3"}}},
		{Name: "two", Binary: "two", VersionCmd: []string{"two", "--version"}, Strategies: []agents.UpdateStrategy{{Kind: agents.KindNpm, Package: "pkg-two"}}},
	}
	runAllWithEvents(context.Background(), list, env, options{}, nil)

	data, _ := os.ReadFile(record)
	calls := strings.Split(strings.TrimSpace(string(data)), "\n")
	sort.Strings(calls)
	want := []string{"install -g pkg-one@1.2.3", "install -g pkg-two@latest"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("npm calls = %q, want %q", calls, want)
	}
}

func TestRunAllWithEventsCanceledKeepsPerAgentResults(t *testing.T) {
	// A context canceled before scheduling must not collapse every unscheduled
	// agent onto results[0]; each agent keeps its own slot (as skipped).
	env := nodeIntegrationEnv(t, map[string]string{
		"npm": fakeNpm("", []string{"pkg-one", "pkg-two"}, false, ""),
		"one": "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
		"two": "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	results := runAllWithEvents(ctx, nodeTestAgents(), env, options{}, nil)
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(results))
	}
	if results[0].Agent.Name != "one" || results[1].Agent.Name != "two" {
		t.Fatalf("results collapsed: [0]=%q [1]=%q", results[0].Agent.Name, results[1].Agent.Name)
	}
	for _, res := range results {
		if res.Status != agents.StatusSkipped {
			t.Fatalf("%s status = %q, want skipped", res.Agent.Name, res.Status)
		}
	}
}

// A dry run gives up on slow detection after a while. That is not an interrupt,
// and JSON must keep saying what detection found.
func TestSlowDryRunIsNotCanceled(t *testing.T) {
	list := append(nodeTestAgents(), agents.Agent{Name: "gone", Binary: "gone", Strategies: nodeTestAgents()[0].Strategies})
	for _, tc := range []struct {
		name      string
		interrupt bool
		want      []string
	}{
		{"out of time", false, []string{agents.ReasonManualInstall, agents.ReasonManualInstall, agents.ReasonMissing}},
		{"interrupted", true, []string{agents.ReasonCanceled, agents.ReasonCanceled, agents.ReasonCanceled}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := nodeIntegrationEnv(t, map[string]string{
				"npm": "#!/bin/sh\n/bin/sleep 0.3\n",
				"one": "#!/bin/sh\necho 1.0.0\n",
				"two": "#!/bin/sh\necho 1.0.0\n",
			})
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			if tc.interrupt {
				ctx, cancel = context.WithCancel(t.Context())
				time.AfterFunc(50*time.Millisecond, cancel)
			}
			var got []string
			for _, res := range runAllWithEvents(ctx, list, env, options{DryRun: true}, nil) {
				got = append(got, res.Reason)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("reasons = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRunCheckInterruptedLookupIsNotMissing(t *testing.T) {
	env := nodeIntegrationEnv(t, map[string]string{
		"npm": "#!/bin/sh\n/bin/sleep 0.3\n",
		"one": "#!/bin/sh\necho 1.0.0\n",
	})
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	res := runCheck(ctx, nodeTestAgents()[:1], env)[0]
	if res.State != checkUnknown || res.Reason != agents.ReasonCanceled {
		t.Fatalf("state %q, reason %q, want unknown and canceled", res.State, res.Reason)
	}
}

func TestRunAllWithEventsBatchFailureFallsBackPerPackage(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "npm-calls.txt")
	// The batch (>1 package) fails; each single-package retry succeeds.
	env := nodeIntegrationEnv(t, map[string]string{
		"npm": fakeNpm(record, []string{"pkg-one", "pkg-two"}, true, ""),
		"one": "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
		"two": "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
	})

	results := runAllWithEvents(context.Background(), nodeTestAgents(), env, options{}, nil)

	data, _ := os.ReadFile(record)
	calls := string(data)
	if !strings.Contains(calls, "install -g pkg-one@latest pkg-two@latest") {
		t.Fatalf("expected a batch attempt, calls:\n%s", calls)
	}
	if !strings.Contains(calls, "install -g pkg-one@latest\n") || !strings.Contains(calls, "install -g pkg-two@latest\n") {
		t.Fatalf("expected per-package fallback calls, calls:\n%s", calls)
	}
	// Both fell back to a successful single update -> not failed.
	for _, res := range results {
		if res.Status == agents.StatusFailed {
			t.Fatalf("%s unexpectedly failed after fallback", res.Agent.Name)
		}
	}
}

func TestRunAllWithEventsExcludesPinnedFromBatch(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "npm-calls.txt")
	env := nodeIntegrationEnv(t, map[string]string{
		"npm":   fakeNpm(record, []string{"pkg-one", "pkg-two", "pkg-three"}, false, ""),
		"one":   "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
		"two":   "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
		"three": "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
	})
	list := []agents.Agent{
		{Name: "one", Binary: "one", VersionCmd: []string{"one", "--version"}, Strategies: []agents.UpdateStrategy{{Kind: agents.KindNpm, Package: "pkg-one", Version: "9.9.9"}}},
		{Name: "two", Binary: "two", VersionCmd: []string{"two", "--version"}, Strategies: []agents.UpdateStrategy{{Kind: agents.KindNpm, Package: "pkg-two"}}},
		{Name: "three", Binary: "three", VersionCmd: []string{"three", "--version"}, Strategies: []agents.UpdateStrategy{{Kind: agents.KindNpm, Package: "pkg-three"}}},
	}
	runAllWithEvents(context.Background(), list, env, options{}, nil)

	calls := strings.Split(strings.TrimSpace(string(mustRead(t, record))), "\n")
	var pinned, batch bool
	for _, c := range calls {
		if c == "install -g pkg-one@9.9.9" {
			pinned = true
		}
		// the two unpinned agents batch together (package order is sorted)
		if strings.Contains(c, "pkg-two@latest") && strings.Contains(c, "pkg-three@latest") {
			batch = true
		}
		if strings.Contains(c, "pkg-one") && strings.Contains(c, "pkg-two") {
			t.Fatalf("pinned agent was batched: %q", c)
		}
	}
	if !pinned {
		t.Fatalf("missing pinned single call; calls=%q", calls)
	}
	if !batch {
		t.Fatalf("missing batched @latest call; calls=%q", calls)
	}
}

func TestRunAllSkipsNodeUpdateWhenAtLatest(t *testing.T) {
	record, env, list := npmSkipFixture(t, "2.0.0", "2.0.0", "")
	results := runAllWithEvents(context.Background(), list, env, options{}, nil)
	if calls := recordedCalls(t, record); calls != "" {
		t.Fatalf("update must be skipped when installed == latest; npm calls = %q", calls)
	}
	if results[0].Status != agents.StatusUnchanged {
		t.Fatalf("status = %q, want unchanged", results[0].Status)
	}
	if !strings.Contains(results[0].Explain, "already at latest") {
		t.Fatalf("explain = %q, want already-at-latest hint", results[0].Explain)
	}
}

func TestRunAllRunsNodeUpdateWhenOutdated(t *testing.T) {
	record, env, list := npmSkipFixture(t, "2.0.0", "3.0.0", "")
	runAllWithEvents(context.Background(), list, env, options{}, nil)
	if calls := recordedCalls(t, record); calls != "install -g pkg-one@latest" {
		t.Fatalf("outdated package must update; npm calls = %q", calls)
	}
}

func TestRunAllForceRunsUpdateWhenAtLatest(t *testing.T) {
	record, env, list := npmSkipFixture(t, "2.0.0", "2.0.0", "")
	runAllWithEvents(context.Background(), list, env, options{Force: true}, nil)
	if calls := recordedCalls(t, record); calls != "install -g pkg-one@latest" {
		t.Fatalf("--force must run the update; npm calls = %q", calls)
	}
}

func TestRunAllSkipsPinnedNodeUpdateOnlyAtExactPin(t *testing.T) {
	// Installed == pin: nothing to do.
	record, env, list := npmSkipFixture(t, "1.2.3", "9.9.9", "1.2.3")
	runAllWithEvents(context.Background(), list, env, options{}, nil)
	if calls := recordedCalls(t, record); calls != "" {
		t.Fatalf("pinned at target must skip; npm calls = %q", calls)
	}

	// Installed newer than pin: the pin is a downgrade target and must run.
	record, env, list = npmSkipFixture(t, "2.0.0", "9.9.9", "1.2.3")
	runAllWithEvents(context.Background(), list, env, options{}, nil)
	if calls := recordedCalls(t, record); calls != "install -g pkg-one@1.2.3" {
		t.Fatalf("pin mismatch must run the pinned install; npm calls = %q", calls)
	}
}

func TestRunAllSkipsTaggedNodeUpdateWhenAtTagVersion(t *testing.T) {
	record, env, list := npmSkipFixture(t, "2.0.0-beta.1", "2.0.0-beta.1", "beta")
	results := runAllWithEvents(context.Background(), list, env, options{}, nil)
	if calls := recordedCalls(t, record); calls != "" {
		t.Fatalf("tagged package at target must skip; npm calls = %q", calls)
	}
	if results[0].Status != agents.StatusUnchanged {
		t.Fatalf("status = %q, want unchanged", results[0].Status)
	}
}

func TestRunAllOpenCodeAliasesUpdateOwningPackageOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink fixtures are POSIX-only")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	pkg := filepath.Join(root, "install", "global", "node_modules", "@opencode", "cli")
	for _, dir := range []string{bin, filepath.Join(pkg, "bin")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	writeExec(t, filepath.Join(pkg, "bin"), "opencode.exe", "#!/bin/sh\necho 2.0.11\n")
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte(`{"name":"@opencode/cli","version":"2.0.11","bin":{"opencode":"bin/opencode.exe","opencode2":"bin/opencode.exe"}}`), 0644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"opencode", "opencode2"} {
		if err := os.Symlink(filepath.Join(pkg, "bin", "opencode.exe"), filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	record := filepath.Join(root, "calls")
	fakePathEnv(t, nil)
	writeExec(t, bin, "bun", "#!/bin/sh\ncase \"$1 $2\" in\n'pm bin') echo "+shellQuote(bin)+" ;;\n'add -g') echo \"$@\" >> "+shellQuote(record)+" ;;\nesac\n")
	t.Setenv("PATH", bin)
	selected := []agents.Agent{defaultAgent(t, "opencode"), defaultAgent(t, "opencode2")}
	for _, dry := range []bool{true, false} {
		results := runAllWithEvents(context.Background(), selected, newTestEnv(), options{DryRun: dry, Force: true}, nil)
		for _, got := range results {
			if got.UpdateCmd != "bun add -g @opencode/cli@latest" {
				t.Fatalf("dry=%v update = %q", dry, got.UpdateCmd)
			}
		}
	}
	if got := strings.TrimSpace(string(mustRead(t, record))); got != "add -g @opencode/cli@latest" {
		t.Fatalf("manager calls = %q", got)
	}
}

func TestShouldShowUIRejectsNullDevice(t *testing.T) {
	out, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	original := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = original }()
	if shouldShowUI(options{}) {
		t.Fatal("enabled terminal dashboard on null device")
	}
}

func TestRunAllVSCodeUpdateRefreshesAfterVersion(t *testing.T) {
	verFile := filepath.Join(t.TempDir(), "ver")
	if err := os.WriteFile(verFile, []byte("1.0.0"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, env := fakePathEnv(t, map[string]string{
		"code": "#!/bin/sh\ncase \"$1\" in\n" +
			"  --list-extensions) read v < '" + verFile + "'; echo \"rooveterinaryinc.roo-cline@$v\" ;;\n" +
			"  --install-extension) echo 2.0.0 > '" + verFile + "' ;;\n" +
			"esac\n",
	})
	results := runAllWithEvents(context.Background(), []agents.Agent{defaultAgent(t, "roocode")}, env, options{Force: true}, nil)
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	res := results[0]
	if res.Status != agents.StatusUpdated || res.Before != "1.0.0" || res.After != "2.0.0" {
		t.Fatalf("roocode update = status:%q before:%q after:%q, want updated 1.0.0->2.0.0", res.Status, res.Before, res.After)
	}
}

func TestCanPrefetchVersion(t *testing.T) {
	_, env := fakePathEnv(t, map[string]string{
		"opencode":     "#!/bin/sh\necho 1.0.0\n",
		"cursor-agent": "#!/bin/sh\necho 1.0.0\n",
		"cline":        "#!/bin/sh\necho 1.0.0\n",
	})
	if !canPrefetchVersion(defaultAgent(t, "opencode"), env) {
		t.Fatal("opencode (installed binary, unambiguous versionCmd) should allow eager prefetch")
	}
	if canPrefetchVersion(defaultAgent(t, "claude"), env) {
		t.Fatal("missing binary should not prefetch")
	}
	if canPrefetchVersion(defaultAgent(t, "cursor"), env) {
		t.Fatal("cursor (strategy overrides binary/versionCmd) should not prefetch")
	}
	if canPrefetchVersion(defaultAgent(t, "cline"), env) {
		t.Fatal("cline (has a VS Code strategy) should not prefetch")
	}
}

func TestDryRunReportsPlan(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	withFakeCommands(t, map[string]fakeCommand{"claude": {version: "1.0.0"}})
	out := captureStdout(t, func() {
		results := runAllWithEvents(t.Context(), []agents.Agent{defaultAgent(t, "claude")}, newTestEnv(), options{DryRun: true}, nil)
		printSummary(results, nil)
	})
	if out != "dry-run: claude\n" {
		t.Errorf("preview claimed an update: %q", out)
	}
	out = captureStdout(t, func() {
		runAllWithUI(t.Context(), []agents.Agent{defaultAgent(t, "claude")}, newTestEnv(), options{DryRun: true})
	})
	if !strings.Contains(out, "claude  planned     1.0.0") || strings.Contains(out, "updated") {
		t.Fatalf("dashboard counted previews as successful updates: %q", out)
	}
}

func TestNodeCustomCommand(t *testing.T) {
	for _, n := range []int{1, 2} {
		record := filepath.Join(t.TempDir(), "calls")
		env := nodeIntegrationEnv(t, map[string]string{
			"npm":    fakeNpm(record, []string{"pkg-one", "pkg-two"}, false, ""),
			"custom": "#!/bin/sh\necho \"$# $1\" >> " + shellQuote(record) + "\n",
		})
		list := nodeTestAgents()[:n]
		list[0].Strategies[0].Command = []string{"custom", "my flags"}
		preview := runAllWithEvents(t.Context(), list, env, options{DryRun: true}, nil)
		if preview[0].UpdateCmd != `custom "my flags"` {
			t.Errorf("%d agents: preview replaced custom command with %q", n, preview[0].UpdateCmd)
		}
		runAllWithEvents(t.Context(), list, env, options{Serial: true}, nil)
		want := "1 my flags"
		if n == 2 {
			want += "\ninstall -g pkg-two@latest"
		}
		if got := recordedCalls(t, record); got != want {
			t.Errorf("%d agents: batching replaced custom command, calls %q", n, got)
		}
	}
}

func twoInstalledPackages(t *testing.T) string {
	t.Helper()
	prefix := t.TempDir()
	for pkg, v := range map[string]string{"pkg-one": "2.0.0", "pkg-two": "1.0.0"} {
		dir := filepath.Join(prefix, "lib", "node_modules", pkg)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"`+pkg+`","version":"`+v+`"}`), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(prefix, "bin")
}

func TestPartialNodeBatch(t *testing.T) {
	record := filepath.Join(t.TempDir(), "calls")
	env := nodeIntegrationEnv(t, map[string]string{"npm": fakeNpmWithBinDir(record, twoInstalledPackages(t), nil, false, "2.0.0")})
	results := runAllWithEvents(t.Context(), nodeTestAgents(), env, options{}, nil)
	if got := recordedCalls(t, record); got != "install -g pkg-two@latest" {
		t.Fatalf("batch reinstalled current package: %q", got)
	}
	if results[0].Status != agents.StatusUnchanged || results[1].UpdateCmd != "npm install -g pkg-two@latest" {
		t.Fatalf("filtered results: %+v", results)
	}
}

func TestSameManagerConcurrentProbesSerialUpdates(t *testing.T) {
	// Neither probe can finish until both reach the registry. A lock across
	// reads makes the first request hit the registry client's own timeout.
	var started atomic.Int32
	both := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if started.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
			_, _ = w.Write([]byte(`{"version":"3.0.0"}`))
		case <-r.Context().Done():
			t.Error("manager lock serialized registry probes")
		}
	}))
	defer server.Close()
	record := filepath.Join(t.TempDir(), "calls")
	script := `#!/bin/sh
if [ -f "$CALLS" ]; then echo "refresh ${0##*/}" >> "$CALLS"; fi
echo 1.0.0
`
	env := nodeIntegrationEnv(t, map[string]string{
		"npm": fakeNpmWithBinDir(record, twoInstalledPackages(t), nil, false, ""),
		"one": script, "two": script,
	})
	t.Setenv("CALLS", record)
	t.Setenv("UCA_NO_REGISTRY_HTTP", "")
	t.Setenv("npm_config_registry", server.URL)
	list := nodeTestAgents()
	for _, a := range list {
		a.Strategies[0].Version = "beta"
	}
	runAllWithEvents(t.Context(), list, env, options{}, nil)
	one := "install -g pkg-one@beta\nrefresh one"
	two := "install -g pkg-two@beta\nrefresh two"
	if got := recordedCalls(t, record); got != one+"\n"+two && got != two+"\n"+one {
		t.Fatalf("installs and refreshes must serialize: %q", got)
	}
	if started.Load() != 2 {
		t.Fatalf("expected two registry probes, got %d", started.Load())
	}
}

func TestShimRefresh(t *testing.T) {
	_, env := fakePathEnv(t, map[string]string{"claude": `#!/bin/sh
case "$1" in
update) echo 2.0.0 > "$HOME/version" ;;
--version) if [ -f "$HOME/version" ]; then echo 2.0.0; else echo 1.0.0; fi ;;
esac
`})
	t.Setenv("UCA_NO_VERSION_CACHE", "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	prev := verCache
	verCache = vercache.Open()
	t.Cleanup(func() { verCache = prev })
	agent := defaultAgent(t, "claude")
	res := runAllWithEvents(t.Context(), []agents.Agent{agent}, env, options{}, nil)[0]
	if res.Before != "1.0.0" || res.After != "2.0.0" {
		t.Fatalf("stale shim version: %s -> %s", res.Before, res.After)
	}
	if v, ok := verCache.Get(agent.VersionCmd); !ok || v != "2.0.0" {
		t.Fatalf("stale cache after update: %q", v)
	}
}

func TestNodeVersionNeverUsesExtension(t *testing.T) {
	list, err := parseConfigAgents([]byte(`{"agents":[{"name":"mixed","binary":"mixed","extensionId":"example.foo","strategies":[{"kind":"npm","package":"mixed"},{"kind":"vscode","extensionId":"example.foo"}]}]}`), "cfg")
	if err != nil {
		t.Fatal(err)
	}
	env := nodeIntegrationEnv(t, map[string]string{"npm": fakeNpm("", []string{"mixed"}, false, ""), "code": "#!/bin/sh\necho example.foo@7.8.9\n"})
	res := runAllWithEvents(t.Context(), list, env, options{DryRun: true}, nil)[0]
	if res.Method != "npm" || res.Before != "" {
		t.Fatalf("npm version must be empty without a CLI, got %s %q", res.Method, res.Before)
	}
}
