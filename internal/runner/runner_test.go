//go:build !windows

package runner

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRunCapturesCombinedOutput(t *testing.T) {
	out, code, _, err := Run(context.Background(), []string{"sh", "-c", "echo hello; echo oops 1>&2"}, time.Second)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if !strings.Contains(out, "hello") || !strings.Contains(out, "oops") {
		t.Fatalf("combined output missing streams: %q", out)
	}
}

func TestRunStdoutDiscardsStderr(t *testing.T) {
	out, code, _, _ := RunStdout(context.Background(), []string{"sh", "-c", "echo out; echo err 1>&2"}, time.Second)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if strings.Contains(out, "err") || !strings.Contains(out, "out") {
		t.Fatalf("RunStdout should capture stdout only; got %q", out)
	}
}

func TestRunExitCode(t *testing.T) {
	_, code, _, _ := Run(context.Background(), []string{"sh", "-c", "exit 7"}, time.Second)
	if code != 7 {
		t.Fatalf("code=%d, want 7", code)
	}
}

func TestRunTimeoutIsResponsive(t *testing.T) {
	start := time.Now()
	_, code, _, _ := Run(context.Background(), []string{"sh", "-c", "sleep 30"}, 500*time.Millisecond)
	if code != ExitCodeTimeout {
		t.Fatalf("code=%d, want ExitCodeTimeout (%d)", code, ExitCodeTimeout)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("timeout not responsive: took %s", elapsed)
	}
}

func TestRunCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, code, _, _ := Run(ctx, []string{"sh", "-c", "sleep 30"}, 0)
	if code != ExitCodeCanceled {
		t.Fatalf("code=%d, want ExitCodeCanceled (%d)", code, ExitCodeCanceled)
	}
}

func TestRunEmptyArgsDoesNotPanic(t *testing.T) {
	_, code, _, err := Run(context.Background(), nil, time.Second)
	if err == nil || code != 1 {
		t.Fatalf("Run(nil) = code %d, err %v; want code 1 and error", code, err)
	}
	_, code, _, err = RunStdout(context.Background(), []string{""}, time.Second)
	if err == nil || code != 1 {
		t.Fatalf("RunStdout([\"\"]) = code %d, err %v; want code 1 and error", code, err)
	}
}

func TestRunOrphanedGrandchildDoesNotHangOrDropOutput(t *testing.T) {
	start := time.Now()
	out, code, _, err := Run(context.Background(), []string{"sh", "-c", "sleep 30 & echo done"}, 0)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v out=%q", code, err, out)
	}
	if strings.TrimSpace(out) != "done" {
		t.Fatalf("out = %q, want %q", out, "done\n")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("orphaned grandchild delayed return: took %s", elapsed)
	}
}

func TestRunDrainsLargeOutput(t *testing.T) {
	out, code, _, err := Run(context.Background(), []string{"sh", "-c", "awk 'BEGIN { for (i=0; i<4000; i++) printf \"%064d\\n\", i }'"}, 0)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	const wantBytes = 4000 * 65
	if len(out) != wantBytes {
		t.Fatalf("len(out) = %d, want %d", len(out), wantBytes)
	}
}

// Updaters can leave a process running, such as a restarted daemon.
func TestRunLeavesBackgroundProcessRunning(t *testing.T) {
	finished := filepath.Join(t.TempDir(), "finished")
	t.Setenv("FINISHED", finished)
	if _, code, _, err := Run(context.Background(), []string{"sh", "-c", `(sleep 0.3; : > "$FINISHED") & echo done`}, 0); code != 0 || err != nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(finished); err == nil {
			return
		}
	}
	t.Fatal("Run killed a background process of a command that had succeeded")
}

// A child forked while its group is being killed can miss that signal. This
// command forks as fast as it can; a child that outlives the timeout says so.
func TestRunTimeoutKillsForkingCommand(t *testing.T) {
	dir := t.TempDir()
	for i := range 25 {
		survivor := filepath.Join(dir, strconv.Itoa(i))
		t.Setenv("SURVIVOR", survivor)
		if _, code, _, _ := Run(context.Background(), []string{"sh", "-c", `while :; do (sleep 0.4; : > "$SURVIVOR") & done`}, 20*time.Millisecond); code != ExitCodeTimeout {
			t.Fatalf("code=%d, want ExitCodeTimeout", code)
		}
		// On a busy machine the timeout can come late, after a child is done.
		_ = os.Remove(survivor)
	}
	time.Sleep(600 * time.Millisecond)
	if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
		t.Fatalf("children outlived the timeout in %d of 25 runs (err %v)", len(left), err)
	}
}

func TestDrainPipeTakesFullPipe(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	if err := pw.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	full, _ := pw.Write(make([]byte, 4<<20)) // stops when the pipe is full
	var out bytes.Buffer
	drainPipe(pr, &out)
	if full == 0 || out.Len() != full {
		t.Fatalf("drained %d of the %d bytes in a full pipe", out.Len(), full)
	}
}

// A file stands in for a pipe that another process refills as fast as it is
// read: there is always more to take.
func TestDrainPipeEndsWhileOthersWrite(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "endless"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 16 << 20
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	drainPipe(f, &out)
	if out.Len() == size {
		t.Fatalf("drainPipe took all %d bytes, more than a pipe holds", size)
	}
}
