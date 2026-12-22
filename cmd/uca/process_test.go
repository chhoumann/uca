// Black-box tests: run the real main() in a child process and check what
// scripts depend on - exit codes, streams, and output free of escapes.
package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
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
		"droid": "#!/bin/sh\ncase \"$1\" in --version) echo 1.38.2 ;; update) echo downloading; echo 'Error: EACCES: permission denied, open droid'; echo '    at stack frame'; exit 3 ;; esac\n",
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
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			started := filepath.Join(t.TempDir(), "started")
			fakePathEnv(t, map[string]string{
				"claude": "#!/bin/sh\ncase \"$1\" in --version) echo 1.0.0 ;; update) : > '" + started + "'; exec /bin/sleep 60 ;; esac\n",
			})
			cmd := ucaCommand("--only claude")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(20 * time.Second); !fileExists(started); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					_ = cmd.Process.Kill()
					t.Fatal("update never started")
				}
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			if code := cmd.ProcessState.ExitCode(); code != 130 {
				t.Fatalf("exit code = %d, want 130", code)
			}
		})
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestPipedOutput(t *testing.T) {
	fakeMachine(t)
	_, out, _ := runUCA(t, "--only claude,amp,droid,pi")
	if strings.ContainsAny(out, "\x1b\r") {
		t.Fatalf("piped output contains terminal control characters: %q", out)
	}
	for _, want := range []string{
		"claude: 2.1.353 -> 2.1.354 (",
		"amp: unchanged 1.0.0 (0s)\n",
		"droid: failed (permission) 1.38.2 (0s)\n",
		"pi: skipped (missing)\n",
		// Nobody is there to rerun a cron job with -v, so the log is complete.
		"==> droid\ndownloading\nError: EACCES: permission denied, open droid\n    at stack frame\n",
		"updated: claude\nunchanged: amp\nskipped (missing): pi\nfailed: droid\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("piped output is missing %q; got:\n%s", want, out)
		}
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
