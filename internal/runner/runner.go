// Package runner runs external commands with consistent timeout, cancellation, and
// process-group handling. Run captures combined stdout+stderr; RunStdout captures
// stdout only (detection parsers depend on a banner-free stdout). On
// timeout/cancellation the whole process group is killed (see proc_unix.go) and
// the result is classified as ExitCodeTimeout/ExitCodeCanceled.
package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"
)

const (
	// ExitCodeTimeout / ExitCodeCanceled are synthetic exit codes the runner
	// returns when a command is killed by its deadline or by user cancellation.
	ExitCodeTimeout  = 124
	ExitCodeCanceled = 130
)

// Run executes a command capturing combined stdout+stderr.
func Run(ctx context.Context, args []string, timeout time.Duration) (string, int, time.Duration, error) {
	return run(ctx, args, timeout, true)
}

// RunStdout executes a command capturing stdout only (stderr discarded).
func RunStdout(ctx context.Context, args []string, timeout time.Duration) (string, int, time.Duration, error) {
	return run(ctx, args, timeout, false)
}

// run executes a command with the shared timeout, cancellation, process-group,
// trace, and exit-code classification handling. combined selects whether stderr
// is captured alongside stdout or discarded.
func run(ctx context.Context, args []string, timeout time.Duration, combined bool) (string, int, time.Duration, error) {
	if len(args) == 0 || args[0] == "" {
		return "", 1, 0, errors.New("empty command")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()
	cmdCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		cmdCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	pr, pw, err := os.Pipe()
	if err != nil {
		return "", 1, time.Since(start), err
	}
	defer pr.Close()

	cmd := exec.CommandContext(cmdCtx, args[0], args[1:]...)
	// Connecting Stdout (and optionally Stderr) directly to an *os.File pipe
	// lets Wait return as soon as the direct child exits, while our reader
	// drains buffered output cleanly without an arbitrary WaitDelay cutoff.
	cmd.Stdout = pw
	if combined {
		cmd.Stderr = pw
	}
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		duration := time.Since(start)
		code := classify(cmdCtx, ctx, err)
		trace(args, start, duration, code)
		return "", code, duration, err
	}
	_ = pw.Close()

	var out bytes.Buffer
	copyDone := make(chan struct{})
	go func() {
		defer close(copyDone)
		_, _ = io.Copy(&out, pr)
	}()

	err = cmd.Wait()
	select {
	case <-copyDone:
	default:
		// If a grandchild in the child's process group inherited the write end
		// of the pipe, terminate the remaining group so the pipe reaches EOF
		// after all buffered bytes written by the child are drained.
		cleanupProcessGroup(cmd)
		<-copyDone
	}

	duration := time.Since(start)
	code := 0
	if err != nil {
		code = classify(cmdCtx, ctx, err)
	}
	trace(args, start, duration, code)
	if code == 0 {
		return out.String(), 0, duration, nil
	}
	return out.String(), code, duration, err
}

// classify maps a finished command's error to an exit code, preferring the
// context state (a SIGKILL'd child surfaces as an ExitError, not a context
// error).
func classify(cmdCtx, ctx context.Context, err error) int {
	if cmdCtx.Err() == context.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
		return ExitCodeTimeout
	}
	if ctx.Err() == context.Canceled || errors.Is(err, context.Canceled) {
		return ExitCodeCanceled
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	return 1
}
