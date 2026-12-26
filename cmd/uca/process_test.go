// Black-box tests: run the real main() in a child process and check what
// scripts depend on - exit codes, streams, and output free of escapes.
package main

import (
	"bytes"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

const ucaArgsEnv = "UCA_TEST_ARGS"

// TestMain turns the test binary into uca itself when ucaArgsEnv is set.
func TestMain(m *testing.M) {
	if args, ok := os.LookupEnv(ucaArgsEnv); ok {
		os.Args = append([]string{"uca"}, strings.Fields(args)...)
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func ucaCommand(args string) *exec.Cmd {
	cmd := exec.Command(os.Args[0])
	// Under -race every process sleeps a second before exiting; dozens of
	// children make that the whole test time. Races are still detected.
	cmd.Env = append(os.Environ(), ucaArgsEnv+"="+args, "GORACE=atexit_sleep_ms=0")
	return cmd
}

func runUCA(t *testing.T, args string) (code int, stdout, stderr string) {
	t.Helper()
	cmd := ucaCommand(args)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); cmd.ProcessState == nil {
		t.Fatalf("start uca %s: %v", args, err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
}

// fakeMachine installs four agents on an isolated PATH: claude updates, amp is
// already current, droid fails noisily, and codex is outdated in npm.
func fakeMachine(t *testing.T) string {
	t.Helper()
	dir, _ := fakePathEnv(t, map[string]string{
		"npm":   fakeNpm("", []string{"@openai/codex"}, false, "0.179.0"),
		"codex": "#!/bin/sh\necho codex-cli 0.178.1\n",
		"amp":   "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; esac\n",
		"droid": "#!/bin/sh\ncase \"$1\" in --version) echo 1.38.2 ;; update) printf 'downloading 10%%\\rdownloading 99%%\\r\\n\\033[33mnpm warn cleanup Failed to remove some directories\\033[0m\\n\\033[31mError: EACCES: permission denied, open droid\\n    at stack frame\\n'; exit 3 ;; esac\n",
	})
	marker := filepath.Join(dir, "claude-updated")
	writeExec(t, dir, "claude", "#!/bin/sh\ncase \"$1\" in\n"+
		"  --version) if [ -e '"+marker+"' ]; then echo '2.1.354 (Claude Code)'; else echo '2.1.353 (Claude Code)'; fi ;;\n"+
		"  update) /bin/sleep 0.4; : > '"+marker+"' ;;\nesac\n")
	for key, value := range map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(dir, "config"), "UCA_CONFIG": "", "UCA_NO_VERSION_CACHE": "1",
		"TERM": "xterm-256color", "NO_COLOR": "", "LC_ALL": "en_US.UTF-8",
	} {
		t.Setenv(key, value)
	}
	return dir
}

func TestExitCodes(t *testing.T) {
	dir := fakeMachine(t)
	badConfig := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badConfig, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args   string
		config string
		want   int
	}{
		{args: "--help", want: 0},
		{args: "--version", want: 0},
		{args: "--only claude,amp", want: 0},
		{args: "--dry-run", want: 0},
		{args: "--check --only amp", want: 0},
		{args: "--skip amp --only amp", want: 0},
		{args: "--only droid", want: 1},
		{args: "--only droid --json", want: 1},
		{args: "--no-such-flag", want: 2},
		{args: "claude", want: 2},
		{args: "--serial --parallel", want: 2},
		{args: "--concurrency -1", want: 2},
		{args: "--timeout -1s", want: 2},
		{args: "--only bogus", want: 2},
		{args: "--check --json --only bogus", want: 2},
		{args: "--check", config: badConfig, want: 2},
		{args: "--check", want: 10},
		{args: "--check --quiet", want: 10},
		{args: "--check --json", want: 10},
	} {
		t.Run(tc.args+tc.config, func(t *testing.T) {
			t.Setenv("UCA_CONFIG", tc.config)
			if code, out, errOut := runUCA(t, tc.args); code != tc.want {
				t.Fatalf("exit code = %d, want %d\nstdout: %s\nstderr: %s", code, tc.want, out, errOut)
			}
		})
	}
}

func TestInterruptExits130(t *testing.T) {
	// The fake agent blocks in whichever command the mode runs, and says so.
	for args, blocksIn := range map[string]string{"--only claude": "update", "--check --only claude": "--version"} {
		for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
			t.Run(args+" "+sig.String(), func(t *testing.T) {
				fakeMachine(t)
				started := blockingClaude(t, blocksIn)
				cmd := ucaCommand(args)
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				signalOnce(t, cmd, started, sig)
				_ = cmd.Wait()
				if code := cmd.ProcessState.ExitCode(); code != 130 {
					t.Fatalf("exit code = %d, want 130", code)
				}
			})
		}
	}
}

// blockingClaude replaces the fake claude with one that hangs in the given
// subcommand after creating the returned file.
func blockingClaude(t *testing.T, subcommand string) (started string) {
	t.Helper()
	started = filepath.Join(t.TempDir(), "started")
	writeExec(t, os.Getenv("PATH"), "claude", "#!/bin/sh\ncase \"$1\" in "+
		subcommand+") : > '"+started+"'; exec /bin/sleep 60 ;; --version) echo 1.0.0 ;; esac\n")
	return started
}

func signalOnce(t *testing.T, cmd *exec.Cmd, started string, sig os.Signal) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !fileExists(started); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("the fake agent never started")
		}
	}
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

var (
	timeRe     = regexp.MustCompile(` \(\d+\.\ds\)`)
	controlsRe = regexp.MustCompile(`[^\n\t\x20-\x7e]`)
)

func TestPipedOutput(t *testing.T) {
	fakeMachine(t)
	_, out, _ := runUCA(t, "--only claude,amp,droid,pi")
	want := `amp: unchanged 1.0.0
claude: updated 2.1.353 -> 2.1.354
droid: failed (permission) 1.38.2
pi: skipped (missing)

x droid failed: permission
  cause    Error: EACCES: permission denied, open droid
  hint     make the install directory writable, or reinstall without sudo
  command  droid update
  details  uca -v --only droid

updated: claude
unchanged: amp
skipped (missing): pi
failed: droid
`
	if got := timeRe.ReplaceAllString(out, ""); got != want {
		t.Fatalf("piped output =\n%s\nwant\n%s", got, want)
	}
}

// The fake droid prints color, an unterminated style, and carriage returns.
// None of it may reach a pipe, in any mode that shows command output.
func TestPipedVerboseLogIsCompleteAndClean(t *testing.T) {
	fakeMachine(t)
	_, out, errOut := runUCA(t, "-v --only claude,droid")
	if bad := controlsRe.FindString(out + errOut); bad != "" {
		t.Fatalf("piped output contains %q: %q", bad, out+errOut)
	}
	log := "==> droid\ndownloading 10%\ndownloading 99%\nnpm warn cleanup Failed to remove some directories\nError: EACCES: permission denied, open droid\n    at stack frame\n"
	if !strings.Contains(out, log) {
		t.Fatalf("-v did not print the whole log:\n%s\nwant it to contain\n%s", out, log)
	}
}

// An update that leaves the agent unable to report a version must not be shown
// as a plain success at the old version.
func TestUnreadableVersionAfterUpdate(t *testing.T) {
	dir := fakeMachine(t)
	broken := filepath.Join(dir, "broken")
	writeExec(t, dir, "amp", "#!/bin/sh\ncase \"$1\" in --version) [ -e '"+broken+"' ] && exit 1; echo 1.0.0 ;; update) : > '"+broken+"' ;; esac\n")
	code, out, _ := runUCA(t, "--only amp")
	if got := timeRe.ReplaceAllString(out, ""); code != 0 || got != "amp: unknown 1.0.0 -> unknown\nunknown: amp\n" {
		t.Fatalf("exit %d, output %q", code, got)
	}
}

// Whatever an agent prints as its version ends up in a pipe, so it has to be as
// clean as everything else there.
func TestPipedVersionsAreClean(t *testing.T) {
	dir := fakeMachine(t)
	writeExec(t, dir, "amp", "#!/bin/sh\ncase \"$1\" in --version) printf '\\033[32mloading\\rdev-build\\007\\033[0m\\n' ;; esac\n")
	for args, want := range map[string]string{
		"--only amp":         "amp: unchanged loading dev-build\nunchanged: amp\n",
		"--check --only amp": "amp  unknown (loading dev-build)\nunknown: amp\n",
	} {
		if _, out, _ := runUCA(t, args); timeRe.ReplaceAllString(out, "") != want {
			t.Errorf("uca %s = %q, want %q", args, out, want)
		}
	}
}

// versionCmd is optional in the config. Without it there never was a version to
// lose, so the update is not reported as having broken anything.
func TestAgentWithoutVersionCommand(t *testing.T) {
	dir := fakeMachine(t)
	config := filepath.Join(dir, "config.json")
	if err := os.WriteFile(config, []byte(`{"agents":[{"name":"mytool","binary":"mytool","strategies":[{"kind":"native","command":["mytool","update"]}]}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeExec(t, dir, "mytool", "#!/bin/sh\n")
	t.Setenv("UCA_CONFIG", config)
	_, out, _ := runUCA(t, "--only mytool")
	if got := timeRe.ReplaceAllString(out, ""); got != "mytool: updated version unknown\nupdated: mytool\n" {
		t.Fatalf("output = %q", got)
	}
}

func TestUsageErrorIsShort(t *testing.T) {
	fakeMachine(t)
	for args, want := range map[string]string{
		"--chekc":  "uca: unknown option --chekc\nRun 'uca --help' for usage.\n",
		"-z":       "uca: unknown option -z\nRun 'uca --help' for usage.\n",
		"claude":   "uca: unexpected argument \"claude\" (select agents with --only or --skip)\nRun 'uca --help' for usage.\n",
		"--only x": "uca: no agents selected (unknown: x; valid: aider, amp, antigravity, claude, cline, codex, copilot, cursor, droid, gemini, grok, muse, omp, opencode, opencode2, pi, roocode)\n",
	} {
		if _, out, errOut := runUCA(t, args); out != "" || errOut != want {
			t.Errorf("uca %s:\nstdout %q\nstderr %q\nwant   %q", args, out, errOut, want)
		}
	}
}

// --timeout also bounds what uca looks up around the updates. One agent's stuck
// lookup costs that lookup only: every update that uca can name still runs.
func TestTimeoutCoversLookups(t *testing.T) {
	dir := fakeMachine(t)
	const hang = "exec /bin/sleep 8"
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(8 * time.Second):
		}
	}))
	defer registry.Close()
	t.Setenv("UCA_NO_REGISTRY_HTTP", "")
	t.Setenv("npm_config_registry", registry.URL)
	// uca asks the registry only about packages whose installed version it can read.
	pkgDir := filepath.Join(dir, "lib", "node_modules", "@openai", "codex")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(`{"version":"0.178.1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(dir, "installed")
	updated := filepath.Join(dir, "amp-updated")
	for name, body := range map[string]string{
		"npm":   "case \"$1\" in install) echo \"$*\" >> '" + installed + "' ;; prefix) echo '" + dir + "' ;; list) echo '{\"dependencies\":{\"@openai/codex\":{}}}' ;; view) " + hang + " ;; esac",
		"droid": "case \"$1\" in --version) " + hang + " ;; update) echo updated ;; esac",
		"amp":   "case \"$1\" in --version) [ -e '" + updated + "' ] && " + hang + "; echo 1.0.0 ;; update) : > '" + updated + "' ;; esac",
		"agent": hang,
	} {
		writeExec(t, dir, name, "#!/bin/sh\n"+body+"\n")
	}

	start := time.Now()
	code, out, _ := runUCA(t, "--timeout 1s --only claude,codex,droid,amp,cursor")
	if took := time.Since(start); took > 6*time.Second {
		t.Fatalf("uca took %s with --timeout 1s", took)
	}
	want := "amp: unknown 1.0.0 -> unknown\n" +
		"claude: updated 2.1.353 -> 2.1.354\n" +
		"codex: unchanged 0.178.1\n" +
		"droid: updated version unknown\n" +
		"cursor: skipped (timeout)\n" +
		"updated: claude droid\nunknown: amp\nunchanged: codex\nskipped (timeout): cursor\n"
	if got := timeRe.ReplaceAllString(out, ""); code != 1 || got != want {
		t.Fatalf("exit %d, output:\n%s\nwant exit 1 and:\n%s", code, got, want)
	}
	if got := string(mustRead(t, installed)); got != "install -g @openai/codex@latest\n" {
		t.Fatalf("npm ran %q", got)
	}
}

// slowly is a fake command that answers, but not within a --timeout of 1s.
func slowly(answer string) string { return "/bin/sleep 3; " + answer }

// The listing that would say who owns the agent is slower than --timeout. uca
// must not fall through to another way of updating it: that could install a
// second copy.
func TestTimeoutDoesNotChangeUpdateMethod(t *testing.T) {
	for _, tc := range []struct {
		agent   string
		listing string            // the lookup that is too slow
		scripts map[string]string // on top of a fake npm whose bin dir holds the agent
	}{
		{agent: "copilot", listing: "brew list --formula --versions", scripts: map[string]string{"brew": slowly("echo copilot-cli 0.9.0")}},
		{agent: "codex", listing: "npm list -g --depth=0 --json", scripts: map[string]string{
			"npm":  "case \"$1\" in prefix) echo \"${PATH%/bin}\" ;; list) " + slowly("echo '{\"dependencies\":{\"@openai/codex\":{}}}'") + " ;; *) echo \"npm $*\" >> \"$PATH/ran\" ;; esac",
			"pnpm": "case \"$1\" in bin) echo \"$PATH\" ;; list) echo '[{\"dependencies\":{\"@openai/codex\":{}}}]' ;; *) echo \"pnpm $*\" >> \"$PATH/ran\" ;; esac"}},
		{agent: "droid", listing: "npm list -g --depth=0 --json", scripts: map[string]string{
			"npm": "case \"$1\" in prefix) echo /nowhere ;; list) " + slowly("echo '{\"dependencies\":{\"droid\":{}}}'") + " ;; *) echo \"npm $*\" >> \"$PATH/ran\" ;; esac"}},
	} {
		for _, mode := range []struct {
			args, want string
			code       int
		}{
			{"--explain", "AGENT: skipped (timeout)\n  info: `LISTING` ran out of time, so uca cannot tell how to update it\nskipped (timeout): AGENT\n", 1},
			{"--dry-run", "AGENT: skipped (timeout)\nskipped (timeout): AGENT\n", 0},
			{"--check", "AGENT  unknown (timeout)\nunknown: AGENT\n", 0},
		} {
			if mode.args != "--explain" && tc.agent != "copilot" {
				continue // the modes share the resolver
			}
			t.Run(tc.agent+" "+mode.args, func(t *testing.T) {
				fakeMachine(t)
				dir := filepath.Join(t.TempDir(), "bin")
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", dir)
				scripts := map[string]string{
					"npm":    "case \"$1\" in prefix) echo \"${PATH%/bin}\" ;; list) echo '{}' ;; *) echo \"npm $*\" >> \"$PATH/ran\" ;; esac",
					tc.agent: "case \"$1\" in --version) echo 0.9.0 ;; *) echo \"" + tc.agent + " $*\" >> \"$PATH/ran\" ;; esac",
				}
				maps.Copy(scripts, tc.scripts)
				for name, body := range scripts {
					writeExec(t, dir, name, "#!/bin/sh\n"+body+"\n")
				}
				code, out, _ := runUCA(t, "--timeout 1s --only "+tc.agent+" "+mode.args)
				if ran, err := os.ReadFile(filepath.Join(dir, "ran")); err == nil {
					t.Fatalf("uca guessed how to update %s and ran %q", tc.agent, ran)
				}
				want := strings.NewReplacer("AGENT", tc.agent, "LISTING", tc.listing).Replace(mode.want)
				if code != mode.code || out != want {
					t.Fatalf("exit %d, want %d; output:\n%s\nwant:\n%s", code, mode.code, out, want)
				}
			})
		}
	}
}

// Each lookup has the whole limit to itself. Together these take longer than
// it, and the current codex must still be recognized as current.
func TestSlowVersionLeavesTimeForLatest(t *testing.T) {
	dir := fakeMachine(t)
	pkgDir := filepath.Join(dir, "lib", "node_modules", "@openai", "codex")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(`{"version":"0.179.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeExec(t, dir, "codex", "#!/bin/sh\n/bin/sleep 1.2; echo 0.179.0\n")
	writeExec(t, dir, "npm", "#!/bin/sh\ncase \"$1\" in prefix) echo '"+dir+"' ;; view) /bin/sleep 1.2; echo 0.179.0 ;; install) : > '"+dir+"/installed' ;; esac\n")
	code, out, _ := runUCA(t, "--timeout 2s --only codex")
	if fileExists(filepath.Join(dir, "installed")) {
		t.Fatalf("uca reinstalled a current codex; output:\n%s", out)
	}
	if code != 0 || out != "codex: unchanged 0.179.0\nunchanged: codex\n" {
		t.Fatalf("exit %d, output %q", code, out)
	}
}

// npm's bin dir holds codex, but as a link into pnpm's, so pnpm owns it. While
// pnpm has not answered, npm listing the package too does not settle that.
func TestTimeoutDoesNotPickOtherManager(t *testing.T) {
	for _, tc := range []struct{ name, args, pnpm, want, ran string }{
		{"pnpm answers", "", "", "codex: unchanged 0.9.0\nunchanged: codex\n", "pnpm add -g @openai/codex@latest\n"},
		{"pnpm hangs", "--timeout 1s ", "exec /bin/sleep 5", "codex: skipped (timeout)\nskipped (timeout): codex\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeMachine(t)
			prefix := t.TempDir()
			bin, library := filepath.Join(prefix, "bin"), filepath.Join(prefix, "home-library", "pnpm")
			for _, dir := range []string{bin, library} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			writeExec(t, library, "codex", "#!/bin/sh\necho 0.9.0\n")
			if err := os.Symlink(filepath.Join(library, "codex"), filepath.Join(bin, "codex")); err != nil {
				t.Fatal(err)
			}
			const list = "{\"dependencies\":{\"@openai/codex\":{}}}"
			ran := filepath.Join(prefix, "ran")
			writeExec(t, bin, "npm", "#!/bin/sh\ncase \"$1\" in prefix) echo '"+prefix+"' ;; list) echo '"+list+"' ;; install) echo \"npm $*\" >> '"+ran+"' ;; esac\n")
			writeExec(t, bin, "pnpm", "#!/bin/sh\n"+tc.pnpm+"\ncase \"$1\" in bin) echo '"+library+"' ;; list) echo '["+list+"]' ;; add) echo \"pnpm $*\" >> '"+ran+"' ;; esac\n")
			t.Setenv("PATH", bin)
			code, out, _ := runUCA(t, tc.args+"--only codex")
			if got, _ := os.ReadFile(ran); string(got) != tc.ran {
				t.Fatalf("ran %q, want %q", got, tc.ran)
			}
			wantCode := 0
			if tc.ran == "" {
				wantCode = 1
			}
			if got := timeRe.ReplaceAllString(out, ""); code != wantCode || got != tc.want {
				t.Fatalf("exit %d, want %d; output %q, want %q", code, wantCode, got, tc.want)
			}
		})
	}
}

// 124 is what uca calls a command that ran out of time, but a manager can also
// exit with it by itself. That is an ordinary failure.
func TestManagerExiting124IsNotTimeout(t *testing.T) {
	dir := fakeMachine(t)
	for name, body := range map[string]string{"npm": "exit 124", "uv": "exit 124", "aider": "echo 0.9.0", "droid": "echo 0.9.0"} {
		writeExec(t, dir, name, "#!/bin/sh\n"+body+"\n")
	}
	const want = "droid: unchanged 0.9.0\naider: skipped (manual install)\nunchanged: droid\nskipped (manual install): aider\n"
	for _, args := range []string{"", "--timeout 20s "} {
		code, out, _ := runUCA(t, args+"--only droid,aider")
		if got := timeRe.ReplaceAllString(out, ""); code != 0 || got != want {
			t.Errorf("uca %s: exit %d, output:\n%s\nwant:\n%s", args, code, got, want)
		}
	}
}
