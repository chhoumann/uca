package ui

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/version"
	"github.com/mattn/go-runewidth"
)

var (
	plain = Style{}
	utf8  = Style{Unicode: true}
	color = Style{Emphasis: true, Color: true, Grays: true, Unicode: true}
)

func table(s Style, width int, rows ...Row) []string {
	for i := range rows {
		rows[i].Visible = true
	}
	return s.Table(rows, width, time.Now())
}

func TestTableAlignsColumns(t *testing.T) {
	got := table(utf8, 0,
		Row{Name: "claude", Status: agents.StatusUpdated, Before: "2.1.353 (Claude Code)", After: "2.1.354 (Claude Code)", Duration: 1900 * time.Millisecond},
		Row{Name: "opencode", Status: agents.StatusUpdated, Before: "1.19.4", After: "1.19.6", Duration: 12300 * time.Millisecond},
		Row{Name: "gemini", Status: agents.StatusUnchanged, Before: "0.74.1", After: "0.74.1"},
		Row{Name: "droid", Status: agents.StatusFailed, Before: "1.38.2", Duration: 900 * time.Millisecond},
		Row{Name: "cursor", Status: agents.StatusUpdated, Before: "2026.12.11-3fa9c1e", After: "2026.12.18-b07d2aa", Duration: 3500 * time.Millisecond},
	)
	want := []string{
		"✓ claude    updated      1.9s  2.1.353 -> 2.1.354",
		"✓ opencode  updated     12.3s  1.19.4 -> 1.19.6",
		"= gemini    unchanged       -  0.74.1",
		"✗ droid     failed       0.9s  1.38.2",
		"✓ cursor    updated      3.5s  2026.12.11-3fa9c1e -> 2026.12.18-b07d2aa",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Table() =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Columns must not move from one live frame to the next as agents change state
// and slower versions arrive.
func TestTableColumnsHoldStillWhileUpdating(t *testing.T) {
	now := time.Now()
	codex := Row{Name: "codex", Visible: true, Status: agents.StatusUpdating, Start: now, Before: "0.178.1", After: "0.179.0"}
	cursor := Row{Name: "cursor", Visible: true, Status: agents.StatusUpdating, Start: now, Before: "2026.12.11-3fa9c1e"}
	want := -1
	for _, elapsed := range []time.Duration{0, time.Second, 11 * time.Second, 70 * time.Second, 12 * time.Minute} {
		for _, done := range []bool{false, true} {
			if done {
				cursor.Status, cursor.After, cursor.Duration = agents.StatusUnchanged, "2026.12.18-b07d2aa", time.Second
			}
			line := plain.Table([]Row{codex, cursor}, 0, now.Add(elapsed))[0]
			if at := strings.Index(line, "->"); want < 0 {
				want = at
			} else if at != want {
				t.Errorf("after %v (done %v) the arrow moved from column %d to %d: %q", elapsed, done, want, at, line)
			}
		}
	}
}

func TestTableAlignsWideNames(t *testing.T) {
	got := table(plain, 0,
		Row{Name: "測試", Status: agents.StatusUnchanged, Before: "1.0.0"},
		Row{Name: "e\u0301", Status: agents.StatusUnchanged, Before: "1.0.0"},
		Row{Name: "tester", Status: agents.StatusUnchanged, Before: "1.0.0"},
	)
	for _, line := range got {
		before, _, _ := strings.Cut(line, "unchanged")
		if w := runewidth.StringWidth(before); w != 10 {
			t.Errorf("status column starts at cell %d, want 10: %q", w, line)
		}
	}
}

func TestTableColorsOnlyTheVersionPartThatMoved(t *testing.T) {
	got := table(color, 0, Row{Name: "codex", Status: agents.StatusUpdated, Before: "codex-cli 0.178.1", After: "codex-cli 0.179.0"})[0]
	if !strings.HasSuffix(got, "0.178.1\x1b[38;5;243m -> \x1b[0m0.\x1b[32m179.0\x1b[0m") {
		t.Fatalf("version change not highlighted at the moved component: %q", got)
	}
}

func TestTableTruncationKeepsEscapesIntact(t *testing.T) {
	row := Row{Name: "測試-agent", Status: agents.StatusUpdated, Before: "1.0.0", After: "1.1.0", Note: "note"}
	full := runewidth.StringWidth(table(utf8, 0, row)[0])
	for width := 1; width <= full; width++ {
		line := table(color, width, row)[0]
		if strings.Count(line, "\x1b[")%2 != 0 {
			t.Errorf("width %d left a style open: %q", width, line)
		}
		visible := version.StripANSI(line)
		if w := runewidth.StringWidth(visible); w > width || strings.Contains(visible, "\x1b") {
			t.Errorf("width %d rendered %d cells: %q", width, w, line)
		}
		if width < full && !strings.HasSuffix(visible, "…") {
			t.Errorf("width %d cut text without an ellipsis: %q", width, line)
		}
	}
}

func TestTableWithoutUnicodeIsASCII(t *testing.T) {
	for status := range looks {
		line := table(plain, 24, Row{Name: "agent", Status: status, Before: "1.0.0", After: "1.1.0", Note: "a long enough note"})[0]
		if i := strings.IndexFunc(line, func(r rune) bool { return r > 0x7e }); i >= 0 {
			t.Errorf("%s: non-ASCII output without unicode support: %q", status, line)
		}
	}
}

func TestTableSanitizesAgentOutput(t *testing.T) {
	line := table(utf8, 0, Row{Name: "x\ty", Status: agents.StatusFailed, Before: "\x1b[32mbad\r\nversion\x1b[0m"})[0]
	if strings.ContainsAny(line, "\x1b\t\r\n") {
		t.Fatalf("control characters reached the terminal: %q", line)
	}
}

func TestNarrowTableKeepsTheNewVersion(t *testing.T) {
	row := Row{Name: "antigravity", Status: agents.StatusUpdated, Before: "0.178.1", After: "0.179.0", Duration: time.Second}
	if got, want := table(utf8, 60, row)[0], "✓ antigravity  updated      1.0s  0.178.1 -> 0.179.0"; got != want {
		t.Errorf("wide = %q, want %q", got, want)
	}
	if got, want := table(utf8, 47, row)[0], "✓ antigravity  updated     0.178.1 -> 0.179.0"; got != want {
		t.Errorf("narrow = %q, want %q", got, want)
	}
}

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[31mError: boom\x1b[0m\rprogress\n": "Error: boom\nprogress\n",
		"windows\r\nlines\r\n":                   "windows\nlines\n",
		"\x1b]0;title\x07a\x1b(Bb\x1b7c":         "abc",
		"bell\a, C1 \u009b, tab\tkept":           "bell, C1 , tab\tkept",
	} {
		if got := CleanText(in); got != want {
			t.Errorf("CleanText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNoColorKeepsBold(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "1")
	line := table(DetectStyle(), 0, Row{Name: "claude", Status: agents.StatusUpdated, Before: "1.0.0", After: "1.1.0"})[0]
	if codes := regexp.MustCompile(`\x1b\[([0-9;]*)m`).FindAllStringSubmatch(line, -1); len(codes) != 2 || codes[0][1] != "1" || codes[1][1] != "0" {
		t.Fatalf("NO_COLOR row should carry bold and nothing else: %q", line)
	}
}

func TestQuietNeedsA256ColorTerminal(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "")
	t.Setenv("TERM", "linux")
	// A terminal without the 256-color palette reads "38;5;243" as blink.
	if got := DetectStyle().Paint(Quiet, "x"); got != "x" {
		t.Fatalf("Quiet on TERM=linux = %q, want unstyled", got)
	}
}

func TestFormatElapsed(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Second:             "",
		49 * time.Millisecond:    "",
		50 * time.Millisecond:    "0.1s",
		59949 * time.Millisecond: "59.9s",
		59950 * time.Millisecond: "1m00s",
		125 * time.Second:        "2m05s",
		599 * time.Second:        "9m59s",
		725 * time.Second:        "12m",
		3725 * time.Second:       "1h02m",
	} {
		if got := FormatElapsed(d); got != want {
			t.Errorf("FormatElapsed(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestWrapHangsUnderFirstWord(t *testing.T) {
	got := "not installed: " + Wrap("amp, gemini, claude, codex", 15, 30)
	want := "not installed: amp, gemini,\n               claude, codex"
	if got != want {
		t.Fatalf("Wrap() =\n%s\nwant\n%s", got, want)
	}
}

func TestShouldUseUnicodeLocalePrecedence(t *testing.T) {
	// LC_ALL wins: LC_ALL=C must disable unicode even when LANG is UTF-8.
	t.Setenv("LC_ALL", "C")
	t.Setenv("LC_CTYPE", "")
	t.Setenv("LANG", "en_US.UTF-8")
	if shouldUseUnicode() {
		t.Fatal("shouldUseUnicode() = true with LC_ALL=C, want false despite LANG=en_US.UTF-8")
	}

	// With LC_ALL and LC_CTYPE unset, LANG decides.
	t.Setenv("LC_ALL", "")
	if !shouldUseUnicode() {
		t.Fatal("shouldUseUnicode() = false with LANG=en_US.UTF-8, want true")
	}
}

func TestApplyEvent(t *testing.T) {
	var row Row
	ApplyEvent(&row, Event{Phase: agents.PhaseDetect, Show: true, Before: "1.0.0"})
	if !row.Visible || row.Status != agents.StatusPending || row.Before != "1.0.0" {
		t.Fatalf("detected row = %+v", row)
	}
	start := time.Now()
	ApplyEvent(&row, Event{Phase: agents.PhaseStart, Time: start, Before: "1.0.0", After: "1.1.0"})
	if row.Status != agents.StatusUpdating || row.After != "1.1.0" || row.Start != start {
		t.Fatalf("started row = %+v", row)
	}
	ApplyEvent(&row, Event{Phase: agents.PhaseFinish, Status: StatusManual, Note: "note", Duration: 3 * time.Second})
	if row.Status != StatusManual || row.Note != "note" || row.Duration != 3*time.Second {
		t.Fatalf("finished row = %+v", row)
	}
}

func TestFrameStatusLine(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	r := &Renderer{Out: null}
	rows := []Row{{Name: "a"}, {Name: "b"}}

	if boot := r.Frame(rows, time.Now(), 0); len(boot) != 1 || !strings.Contains(boot[0], "detecting 0/2") {
		t.Fatalf("boot frame = %q", boot)
	}
	rows[0] = Row{Name: "a", Visible: true, Status: agents.StatusUpdated}
	rows[1] = Row{Name: "b", Visible: true, Status: agents.StatusPending}
	// A row found late would push the others around, so nothing shows yet.
	if early := r.Frame(rows, time.Now(), 1); len(early) != 1 || !strings.Contains(early[0], "detecting 1/2") {
		t.Fatalf("frame during detection = %q", early)
	}
	frame := r.Frame(rows, time.Now(), 2)
	if len(frame) != 4 || !strings.Contains(frame[3], "1/2 done") {
		t.Fatalf("frame = %q, want two rows, a gap, and 1/2 done", frame)
	}
}

func TestSpinnerHandlesNegativeElapsed(t *testing.T) {
	if utf8.spinner(-5*time.Second) == "" || plain.spinner(-5*time.Second) == "" {
		t.Fatal("spinner(negative) returned empty")
	}
}
