//go:build windows

package runner

import (
	"bytes"
	"os"
	"os/exec"
)

// configureProcessGroup is a no-op on Windows, where process-group signalling
// works differently and the release targets are darwin/linux. exec's default
// context cancellation (kill the child) is used as-is.
func configureProcessGroup(cmd *exec.Cmd) {}

func killProcessGroup(cmd *exec.Cmd) error { return nil }

// drainPipe has nothing to do on Windows: pipes there have no read deadline, so
// the copy only ends at EOF.
func drainPipe(pr *os.File, out *bytes.Buffer) {}
