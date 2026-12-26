//go:build !windows

package runner

import (
	"bytes"
	"os"
	"os/exec"
	"syscall"
)

// configureProcessGroup starts the command in its own process group so that a
// timeout or cancellation can signal the entire tree (the child plus any helper
// processes it forks), not just the direct child. Without this, exec only kills
// the direct child; a forked grandchild keeps running (leaking) and, if it
// inherited the stdout pipe, keeps that pipe open so Wait blocks until it exits.
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := killProcessGroup(cmd); err != nil {
			// Fall back to killing just the process if the group is gone.
			return cmd.Process.Kill()
		}
		return nil
	}
}

func killProcessGroup(cmd *exec.Cmd) error {
	// A negative pid targets the whole process group led by the child.
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// drainPipe appends what is buffered in the pipe to out without blocking. It
// takes one full pipe at most: whatever the command left there is within that,
// and a process it left running could go on writing forever.
func drainPipe(pr *os.File, out *bytes.Buffer) {
	conn, err := pr.SyscallConn()
	if err != nil {
		return
	}
	// A Linux pipe holds 16 pages (PIPE_DEF_BUFFERS), whatever the page size. A
	// macOS pipe holds at most 64 KiB (BIG_PIPE_SIZE), which is never more.
	buf := make([]byte, 16*os.Getpagesize())
	n := 0
	// Control, unlike Read, ignores the expired deadline and never waits.
	_ = conn.Control(func(fd uintptr) {
		for n < len(buf) {
			read, err := syscall.Read(int(fd), buf[n:])
			if err == syscall.EINTR {
				continue
			}
			if read <= 0 {
				return
			}
			n += read
		}
	})
	out.Write(buf[:n])
}
