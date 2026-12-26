// Live dashboard tests on a real pseudo-terminal. A strict terminal emulator
// interprets every byte uca writes and fails on anything it should not emit.
package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/mattn/go-runewidth"
	"golang.org/x/sys/unix"
)

// screen emulates just the sequences uca is allowed to use.
type screen struct {
	t             *testing.T
	width, height int
	lines         []string // scrollback and screen; the last height lines are on screen
	row           int
	carriage      bool // next text overwrites the line from column 0
	overwritten   string
	cursorHidden  bool
	sgr           bool // a color or weight is active
	sgrCodes      map[string]bool
	hides, shows  int
	drawn         strings.Builder // every line ever completed, in order
}

var escapeRe = regexp.MustCompile(`^\x1b\[(\??)([0-9;]*)([A-Za-z])`)

func (s *screen) write(data string) {
	s.t.Helper()
	for len(data) > 0 {
		switch {
		case data[0] == '\r':
			s.commit()
			s.carriage = true
			data = data[1:]
		case data[0] == '\n':
			s.commit()
			s.drawn.WriteString(s.lines[s.row] + "\n")
			if s.sgr {
				s.t.Errorf("style still active at end of line %q", s.lines[s.row])
			}
			s.row++
			if s.row == len(s.lines) {
				s.lines = append(s.lines, "")
			}
			s.carriage = true
			data = data[1:]
		case data[0] == 0x1b:
			m := escapeRe.FindStringSubmatch(data)
			if m == nil {
				s.t.Fatalf("malformed escape sequence: %.20q", data)
			}
			s.escape(m[1], m[2], m[3])
			data = data[len(m[0]):]
		case data[0] < 0x20:
			s.t.Fatalf("unexpected control character %q", data[0])
		default:
			end := strings.IndexFunc(data, func(r rune) bool { return r < 0x20 })
			if end < 0 {
				end = len(data)
			}
			s.text(data[:end])
			data = data[end:]
		}
	}
}

func (s *screen) text(text string) {
	if s.carriage {
		s.overwritten, s.carriage = s.lines[s.row], false
		s.lines[s.row] = ""
	}
	s.lines[s.row] += text
	// While frames are being redrawn, a wrapped line breaks the cursor math.
	if w := runewidth.StringWidth(s.lines[s.row]); s.cursorHidden && w >= s.width {
		s.t.Errorf("line reaches the last of %d columns: %q", s.width, s.lines[s.row])
	}
}

// commit applies what a real terminal shows once the cursor leaves a line that
// was overwritten but not erased: leftovers of the longer previous text.
func (s *screen) commit() {
	if w := runewidth.StringWidth(s.lines[s.row]); runewidth.StringWidth(s.overwritten) > w {
		s.t.Errorf("%q left behind parts of %q", s.lines[s.row], s.overwritten)
	}
	s.overwritten = ""
}

func (s *screen) escape(private, params, final string) {
	n, _ := strconv.Atoi(params)
	switch private + final {
	case "A":
		s.commit()
		if top := max(len(s.lines)-s.height, 0); s.row-n < top {
			s.t.Errorf("cursor moved %d up from line %d, past the top of the screen", n, s.row-top)
		}
		s.row = max(s.row-n, 0)
	case "K":
		if s.carriage {
			s.lines[s.row], s.carriage = "", false
		}
		s.overwritten = ""
	case "J":
		// Only the status line may disappear. Erasing rows to draw them again
		// shows a blank frame in between: flicker.
		if rest := strings.TrimSpace(strings.Join(s.lines[s.row:], "\n")); strings.Contains(rest, "\n") {
			s.t.Errorf("erased visible rows instead of overwriting them: %q", s.lines[s.row:])
		}
		s.lines = s.lines[:s.row+1]
		s.lines[s.row] = ""
		s.overwritten = ""
	case "m":
		s.sgrCodes[params] = true
		s.sgr = params != "0"
	case "?l", "?h":
		if params != "25" {
			s.t.Fatalf("unexpected private mode %s", params)
		}
		s.cursorHidden = final == "l"
		if s.cursorHidden {
			s.hides++
		} else {
			s.shows++
		}
	default:
		s.t.Fatalf("unexpected escape sequence ESC[%s%s%s", private, params, final)
	}
}

// runOnTerminal runs uca on a pty and returns the resulting screen.
func runOnTerminal(t *testing.T, args string, width, height int) *screen {
	t.Helper()
	s, _ := interactOnTerminal(t, args, width, height, nil)
	return s
}

// interactOnTerminal also lets the test act on the running process, and returns
// its exit code.
func interactOnTerminal(t *testing.T, args string, width, height int, act func(*exec.Cmd)) (*screen, int) {
	t.Helper()
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	defer ptmx.Close()
	fd := int(ptmx.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(height), Col: uint16(width)}); err != nil {
		t.Fatal(err)
	}
	tty, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := ucaCommand(args)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	err = cmd.Start()
	tty.Close()
	if err != nil {
		t.Fatal(err)
	}
	if act != nil {
		act(cmd)
	}
	// Reading ends with EIO when uca exits and the last tty handle closes.
	output, _ := io.ReadAll(ptmx)
	s := &screen{t: t, width: width, height: height, lines: []string{""}, sgrCodes: map[string]bool{}}
	s.write(strings.ReplaceAll(string(output), "\r\n", "\n"))
	_ = cmd.Wait()
	return s, cmd.ProcessState.ExitCode()
}

func (s *screen) String() string { return strings.Join(s.lines, "\n") }

func TestTerminalUpdate(t *testing.T) {
	fakeMachine(t)
	for _, width := range []int{120, 80, 40} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			_ = os.Remove(os.Getenv("PATH") + "/claude-updated")
			s := runOnTerminal(t, "--only claude,amp,droid", width, 24)
			if !strings.Contains(s.drawn.String(), "claude  updating") {
				t.Error("never showed the update in progress")
			}
			if s.cursorHidden {
				t.Error("cursor left hidden")
			}
			if width < 80 {
				return
			}
			got := timesRe.ReplaceAllString(s.String(), "")
			want := `= amp     unchanged   1.0.0
✓ claude  updated     2.1.353 -> 2.1.354
✗ droid   failed      1.38.2

✗ droid failed: permission
  cause    Error: EACCES: permission denied, open droid
`
			if !strings.HasPrefix(got, want) || !strings.Contains(got, "\n1 updated, 1 unchanged, 1 failed in ") {
				t.Errorf("final screen =\n%s\nwant prefix\n%s", got, want)
			}
		})
	}
}

// timesRe matches the elapsed column, blank for a command too fast to time.
var timesRe = regexp.MustCompile(`(?m) (?:\d\.\ds|   -)  \b`)

func TestTerminalShorterThanTable(t *testing.T) {
	fakeMachine(t)
	s := runOnTerminal(t, "--only claude,amp,droid", 80, 5)
	for _, name := range []string{"= amp ", "✓ claude "} {
		if n := strings.Count(s.String(), name); n != 1 {
			t.Errorf("%q printed %d times, want 1:\n%s", name, n, s)
		}
	}
}

func TestTerminalNoColor(t *testing.T) {
	fakeMachine(t)
	for _, args := range []string{"--only claude,droid", "--check", "--dry-run --explain", "--help"} {
		t.Run(args, func(t *testing.T) {
			t.Setenv("NO_COLOR", "1")
			s := runOnTerminal(t, args, 80, 24)
			if codes := slices.Sorted(maps.Keys(s.sgrCodes)); !slices.Equal(codes, []string{"0", "1"}) {
				t.Errorf("NO_COLOR should leave only bold, got SGR codes %q", codes)
			}
		})
	}
}

// Interrupting must put the cursor back and replace the live frame, both while
// updating and while checking.
func TestTerminalInterruptRestoresCursor(t *testing.T) {
	for args, blocksIn := range map[string]string{"--only claude": "update", "--check --only claude": "--version"} {
		t.Run(args, func(t *testing.T) {
			fakeMachine(t)
			started := blockingClaude(t, blocksIn)
			s, code := interactOnTerminal(t, args, 80, 24, func(cmd *exec.Cmd) {
				signalOnce(t, cmd, started, os.Interrupt)
			})
			if code != 130 {
				t.Errorf("exit code = %d, want 130", code)
			}
			if s.hides != 1 || s.shows != 1 || s.cursorHidden {
				t.Errorf("cursor hidden %d and shown %d times", s.hides, s.shows)
			}
			if s.sgrCodes["31"] {
				t.Error("canceled agents are colored like failures")
			}
			if !strings.Contains(s.String(), "Interrupted: ") || strings.Contains(s.String(), "done") || strings.Contains(s.String(), "checking") || strings.Contains(s.String(), "unknown") {
				t.Errorf("final screen still shows the live frame:\n%s", s)
			}
		})
	}
}

func TestTerminalUnreadableVersionIsNotGreen(t *testing.T) {
	dir := fakeMachine(t)
	broken := filepath.Join(dir, "broken")
	writeExec(t, dir, "amp", "#!/bin/sh\ncase \"$1\" in --version) [ -e '"+broken+"' ] && exit 1; echo 1.0.0 ;; update) : > '"+broken+"' ;; esac\n")
	s := runOnTerminal(t, "--only amp", 80, 24)
	if !regexp.MustCompile(`(?m)^\? amp  unknown +\S+  1\.0\.0 -> unknown$`).MatchString(s.String()) || s.sgrCodes["32"] {
		t.Fatalf("screen (green used: %v) =\n%s", s.sgrCodes["32"], s)
	}
	if !strings.Contains(s.String(), "the agent no longer reports a version") {
		t.Errorf("no explanation for the unknown version:\n%s", s)
	}
}

func TestTerminalAgentWithoutVersionCommand(t *testing.T) {
	dir := fakeMachine(t)
	config := filepath.Join(dir, "config.json")
	if err := os.WriteFile(config, []byte(`{"agents":[{"name":"mytool","binary":"mytool","strategies":[{"kind":"native","command":["mytool","update"]}]}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeExec(t, dir, "mytool", "#!/bin/sh\n")
	t.Setenv("UCA_CONFIG", config)
	s := runOnTerminal(t, "--only mytool", 80, 24)
	if !regexp.MustCompile(`(?m)^✓ mytool  updated +\S+  version unknown$`).MatchString(s.String()) || strings.Contains(s.String(), "no longer") {
		t.Fatalf("screen =\n%s", s)
	}
}

func TestDumbTerminalGetsPlainLines(t *testing.T) {
	fakeMachine(t)
	t.Setenv("TERM", "dumb")
	s := runOnTerminal(t, "--only amp", 80, 24)
	if got := s.String(); !strings.HasPrefix(got, "amp: unchanged 1.0.0") {
		t.Fatalf("dumb terminal output = %q", got)
	}
}

func TestTerminalDryRunPrintsCommands(t *testing.T) {
	fakeMachine(t)
	s := runOnTerminal(t, "--dry-run --only claude,codex", 80, 24)
	if !strings.Contains(s.String(), "Would run\n  claude  claude update\n  codex   npm install -g @openai/codex@latest\n") {
		t.Fatalf("dry run did not print its commands:\n%s", s)
	}
}

func TestTerminalExplainsTimeout(t *testing.T) {
	dir := fakeMachine(t)
	writeExec(t, dir, "copilot", "#!/bin/sh\necho 0.9.0\n")
	writeExec(t, dir, "brew", "#!/bin/sh\n"+slowly("echo copilot-cli 0.9.0")+"\n")
	for args, summary := range map[string]string{"": "1 updated, 1 timed out", "--check": "2 unknown"} {
		s := runOnTerminal(t, "--timeout 1s --only claude,copilot "+args, 100, 20)
		for _, want := range []string{"? copilot  unknown", timeoutNote, summary, "timeout: " + timeoutHelp} {
			if !strings.Contains(s.String(), want) {
				t.Errorf("uca %s does not say %q:\n%s", args, want, s)
			}
		}
	}
}
