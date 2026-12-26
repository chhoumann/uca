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
	// lets Wait return as soon as the direct child exits.
	cmd.Stdout = pw
	if combined {
		cmd.Stderr = pw
	}
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		duration := time.Since(start)
		code, err := classify(cmdCtx, ctx, err)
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
	if err != nil && cmdCtx.Err() != nil {
		// A child forked while the group was being killed can miss that signal,
		// so signal the group once more now that the command itself is gone.
		_ = killProcessGroup(cmd)
	}
	// A process the command left running can hold the pipe open for as long as
	// it lives, so do not wait for EOF. All the command's own output is already
	// in the pipe: stop the copy, then take what is left.
	_ = pr.SetReadDeadline(time.Now())
	<-copyDone
	drainPipe(pr, &out)

	duration := time.Since(start)
	code := 0
	if err != nil {
		code, err = classify(cmdCtx, ctx, err)
	}
	trace(args, start, duration, code)
	if code == 0 {
		return out.String(), 0, duration, nil
	}
	return out.String(), code, duration, err
}

// classify maps a finished command's error to an exit code, preferring the
// context state (a SIGKILL'd child surfaces as an ExitError, not a context
// error). Only a command that ran out of time gets context.DeadlineExceeded: any
// command can exit with 124 by itself.
func classify(cmdCtx, ctx context.Context, err error) (int, error) {
	if cmdCtx.Err() == context.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
		return ExitCodeTimeout, context.DeadlineExceeded
	}
	if ctx.Err() == context.Canceled || errors.Is(err, context.Canceled) {
		return ExitCodeCanceled, err
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode(), err
	}
	return 1, err
}
