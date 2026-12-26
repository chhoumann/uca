package runner

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// The detached process still holds the output pipe. macOS has no setsid command.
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
