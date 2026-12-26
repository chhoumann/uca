package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Updaters can leave a process running, such as a restarted daemon. It inherits
// the output pipe, and must neither hold up the run nor be killed by it.

func TestRunDoesNotWaitForDetachedProcess(t *testing.T) {
	t.Setenv("DETACHED", filepath.Join(t.TempDir(), "detached"))
	const script = `setsid sh -c ': > "$DETACHED"; exec sleep 5' &
while ! [ -e "$DETACHED" ]; do :; done
awk 'BEGIN { for (i=0; i<4000; i++) printf "%064d\n", i }'`
	start := time.Now()
	out, code, _, err := Run(context.Background(), []string{"sh", "-c", script}, time.Second)
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Run waited %s for a process the command left behind", elapsed)
	}
	if code != 0 || err != nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if want := 4000 * 65; len(out) != want {
		t.Fatalf("len(out) = %d, want %d", len(out), want)
	}
}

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
