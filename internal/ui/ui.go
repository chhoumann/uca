// Package ui renders uca's terminal output: the live dashboard and the styles
// shared with the static report printed below it. It owns a flat view-model
// (Row/Event) so it never depends on the orchestrator's result/options types.
// Lines are built from styled spans and measured before any escape sequence is
// added; Renderer is the only piece that moves the cursor.
package ui

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/version"
	"github.com/mattn/go-runewidth"
	"golang.org/x/term"
)

// Display-only states. Everything else uses the shared agents.Status values.
const (
	StatusManual   agents.Status = "manual"
	StatusCanceled agents.Status = "canceled"
	StatusOutdated agents.Status = "outdated"
	StatusUpToDate agents.Status = "up-to-date"
	StatusUnknown  agents.Status = "unknown"
)

// SGR codes. Only palette colors that stay readable on both light and dark
// themes are used: yellow washes out on white, blue disappears on black, and
// bright black is invisible in Solarized. Text that must be read is left in the
// terminal's own foreground color.
const (
	bold    = "1"
	Red     = "31"
	Green   = "32"
	Magenta = "35"
	cyan    = "36"
)

const frameInterval = 120 * time.Millisecond

// look is how one status appears: glyph, ASCII fallback, word, and color.
type look struct{ glyph, ascii, label, color string }

var looks = map[agents.Status]look{
	agents.StatusPending:   {"·", ".", "pending", ""},
	agents.StatusUpdating:  {"", "", "updating", cyan},
	agents.StatusUpdated:   {"✓", "+", "updated", Green},
	agents.StatusUnchanged: {"=", "=", "unchanged", ""},
	agents.StatusFailed:    {"✗", "x", "failed", Red},
	agents.StatusDryRun:    {"~", "~", "planned", Magenta},
	StatusManual:           {"○", "o", "manual", ""},
	StatusCanceled:         {"✗", "x", "canceled", Red},
	StatusOutdated:         {"↑", "^", "outdated", Magenta},
	StatusUpToDate:         {"=", "=", "up-to-date", ""},
	StatusUnknown:          {"?", "?", "unknown", ""},
}

// Row is one agent's line in a table.
type Row struct {
	Name     string
	Status   agents.Status
	Before   string
	After    string
	Note     string
	Start    time.Time
	Duration time.Duration
	Visible  bool
}

// Event is a flat update-lifecycle event the dashboard consumes. The caller
// adapts its richer event type into this view-model.
type Event struct {
	Index    int
	Phase    string
	Status   agents.Status
	Reason   string
	Before   string
	After    string
	Duration time.Duration
	Time     time.Time
	Show     bool
}

// ApplyEvent folds an event into a row's display state.
func ApplyEvent(row *Row, ev Event) {
	row.Before = ev.Before
	row.After = ev.After
	switch ev.Phase {
	case agents.PhaseDetect:
		row.Visible = ev.Show
		row.Status = agents.StatusPending
	case agents.PhaseStart:
		row.Status = agents.StatusUpdating
		row.Start = ev.Time
	case agents.PhaseFinish:
		row.Status = ev.Status
		row.Note = ""
		row.Duration = ev.Duration
		switch {
		case ev.Status == agents.StatusFailed && ev.Reason == agents.ReasonCanceled:
			row.Status = StatusCanceled
		case ev.Status == agents.StatusFailed:
			row.Note = ev.Reason
		case ev.Status == agents.StatusSkipped && ev.Reason == agents.ReasonManualInstall:
			row.Status = StatusManual
			row.Note = "no supported updater found"
		}
	}
}

// Style is what the terminal can display.
type Style struct {
	Color   bool
	Unicode bool
}

// DetectStyle reads terminal capabilities from the environment.
func DetectStyle() Style {
	return Style{Color: os.Getenv("NO_COLOR") == "" && !IsDumb(), Unicode: shouldUseUnicode()}
}

// IsDumb reports whether the terminal understands no escape sequences at all.
func IsDumb() bool {
	t := strings.ToLower(os.Getenv("TERM"))
	return t == "" || t == "dumb"
}

// Paint wraps text in an SGR code when color is enabled.
func (s Style) Paint(code, text string) string {
	if !s.Color || code == "" || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

// Bold emphasizes text when styling is enabled.
func (s Style) Bold(text string) string { return s.Paint(bold, text) }

// Glyph returns the painted status glyph.
func (s Style) Glyph(status agents.Status) string {
	return s.Paint(looks[status].color, s.glyph(status))
}

func (s Style) glyph(status agents.Status) string {
	if s.Unicode {
		return looks[status].glyph
	}
	return looks[status].ascii
}

func (s Style) ellipsis() string {
	if s.Unicode {
		return "…"
	}
	return "..."
}

func shouldUseUnicode() bool {
	// POSIX precedence: LC_ALL overrides LC_CTYPE, which overrides LANG. The
	// first non-empty variable decides; concatenating them would let a UTF-8
	// LANG leak past LC_ALL=C.
	locale := os.Getenv("LC_ALL")
	if locale == "" {
		locale = os.Getenv("LC_CTYPE")
	}
	if locale == "" {
		locale = os.Getenv("LANG")
	}
	locale = strings.ToUpper(locale)
	// Match both the macOS canonical form (en_US.UTF-8) and the glibc/Linux
	// canonical lowercase form (en_US.utf8) so Linux UTF-8 terminals still get
	// the unicode glyphs.
	return strings.Contains(locale, "UTF-8") || strings.Contains(locale, "UTF8")
}

// span is a run of text sharing one SGR code.
type span struct{ text, code string }

// fit joins spans into one line of at most width cells, ending in an ellipsis
// when something had to be cut. Escape sequences are added after measuring, so
// truncation can never split one. Zero width means unlimited.
func (s Style) fit(spans []span, width int) string {
	total := 0
	for i := range spans {
		spans[i].text = sanitizeSingleLine(spans[i].text)
		total += runewidth.StringWidth(spans[i].text)
	}
	tail := ""
	room := total
	if width > 0 && total > width {
		tail = runewidth.Truncate(s.ellipsis(), width, "")
		room = width - runewidth.StringWidth(tail)
	}
	var b strings.Builder
	for _, sp := range spans {
		text := runewidth.Truncate(sp.text, room, "")
		room -= runewidth.StringWidth(text)
		b.WriteString(s.Paint(sp.code, text))
		if text != sp.text {
			break
		}
	}
	return strings.TrimRight(b.String()+tail, " ")
}

// sanitizeSingleLine strips ANSI escapes and replaces control characters
// (including tabs, CR, LF) with spaces so noisy agent output cannot wrap
// lines or corrupt cursor-up redraw math.
func sanitizeSingleLine(s string) string {
	return strings.Map(func(ch rune) rune {
		if ch < 0x20 || ch == 0x7f {
			return ' '
		}
		return ch
	}, version.StripANSI(s))
}

// Table renders the visible rows with every column aligned: glyph, name,
// status, elapsed time, version change, note. Widths are chosen so that live
// frames hold still: names are measured across all rows, status and time reserve
// their widest value up front, and the variable-width versions come last.
func (s Style) Table(rows []Row, width int, now time.Time) []string {
	nameW, beforeW, timeW := 0, 0, 0
	labelW := len(looks[agents.StatusUnchanged].label)
	for _, row := range rows {
		nameW = max(nameW, runewidth.StringWidth(row.Name))
		if !row.Visible {
			continue
		}
		labelW = max(labelW, len(looks[row.Status].label))
		if row.Status == agents.StatusUpdating || rowElapsed(row, now) != "" {
			timeW = len("59.9s")
		}
		// Arrows line up for ordinary versions. One with a prerelease or commit
		// suffix runs past them instead of pushing every arrow to the right.
		if before, _ := versionPair(row); !strings.ContainsAny(before, "-+") {
			beforeW = max(beforeW, runewidth.StringWidth(before))
		}
	}

	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		if !row.Visible {
			continue
		}
		lk := looks[row.Status]
		glyph := s.glyph(row.Status)
		if row.Status == agents.StatusUpdating {
			glyph = s.spinner(now.Sub(row.Start))
		}
		spans := []span{
			{glyph, lk.color}, {" ", ""},
			{runewidth.FillRight(row.Name, nameW), bold}, {"  ", ""},
			{runewidth.FillRight(lk.label, labelW), lk.color}, {"  ", ""},
		}
		if timeW > 0 {
			spans = append(spans, span{fmt.Sprintf("%*s  ", timeW, rowElapsed(row, now)), ""})
		}
		before, after := versionPair(row)
		if after == "" {
			spans = append(spans, span{before, ""})
		} else {
			shared := sharedPrefix(before, after)
			spans = append(spans, span{runewidth.FillRight(before, beforeW) + " -> " + after[:shared], ""}, span{after[shared:], lk.color})
		}
		if row.Note != "" {
			spans = append(spans, span{"  " + row.Note, lk.color})
		}
		lines = append(lines, s.fit(spans, width))
	}
	return lines
}

func rowElapsed(row Row, now time.Time) string {
	if row.Status == agents.StatusUpdating {
		return FormatElapsed(now.Sub(row.Start))
	}
	return FormatElapsed(row.Duration)
}

// versionPair returns the versions to show. after is empty when there is no
// change to point at.
func versionPair(row Row) (before, after string) {
	before, after = version.Short(row.Before), version.Short(row.After)
	switch {
	case before == after || after == "":
		return before, ""
	case before == "":
		return "unknown", after
	}
	return before, after
}

// sharedPrefix returns how many leading bytes of after repeat before, cut back
// to a version-component boundary, so only the part that moved is highlighted.
func sharedPrefix(before, after string) int {
	cut := 0
	for i := 0; i < len(before) && i < len(after) && before[i] == after[i]; i++ {
		if strings.IndexByte(".-+", after[i]) >= 0 {
			cut = i + 1
		}
	}
	return cut
}

// FormatElapsed renders a duration compactly. Anything that would print as
// "0.0s" is blank: nothing ran.
func FormatElapsed(d time.Duration) string {
	switch {
	case d < 50*time.Millisecond:
		return ""
	case d < 59950*time.Millisecond: // above this, %.1f would print "60.0s"
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	total := int(d.Round(time.Second).Seconds())
	if total < 3600 {
		return fmt.Sprintf("%dm%02ds", total/60, total%60)
	}
	return fmt.Sprintf("%dh%02dm", total/3600, total/60%60)
}

func (s Style) spinner(elapsed time.Duration) string {
	frames := []string{"-", "\\", "|", "/"}
	if s.Unicode {
		frames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	}
	return frames[int(max(elapsed, 0)/frameInterval)%len(frames)]
}

// Wrap breaks text at spaces so that it fits width when every line after the
// first is indented by indent cells and the first starts at that same column.
func Wrap(text string, indent, width int) string {
	var b strings.Builder
	col := indent
	for i, word := range strings.Fields(sanitizeSingleLine(text)) {
		w := runewidth.StringWidth(word)
		switch {
		case i == 0:
		case col+1+w > width:
			b.WriteString("\n" + strings.Repeat(" ", indent))
			col = indent
		default:
			b.WriteByte(' ')
			col++
		}
		b.WriteString(word)
		col += w
	}
	return b.String()
}

// Renderer draws frames to a terminal, tracking how many lines the last frame
// occupied so it can redraw in place.
type Renderer struct {
	Style
	Out   *os.File
	drawn int
}

// NewRenderer builds a Renderer with capabilities detected from the environment.
func NewRenderer(out *os.File) *Renderer {
	return &Renderer{Style: DetectStyle(), Out: out}
}

// Size returns the live terminal size, so a resize mid-run is picked up by the
// next frame. Height is 0 when unknown.
func (r *Renderer) Size() (width, height int) {
	if w, h, err := term.GetSize(int(r.Out.Fd())); err == nil && w > 0 {
		return w, h
	}
	if w, err := strconv.Atoi(strings.TrimSpace(os.Getenv("COLUMNS"))); err == nil && w > 0 {
		return w, 0
	}
	return 80, 0
}

// Frame builds one live frame: the table, then a status line that stays next to
// the cursor.
func (r *Renderer) Frame(rows []Row, start time.Time, detected int) []string {
	now := time.Now()
	width, height := r.Size()
	// Writing the last column leaves the cursor in a pending-wrap state where
	// erase-to-end-of-line would eat the character just written.
	width--
	done, visible := 0, 0
	for _, row := range rows {
		if row.Visible {
			visible++
			if row.Status != agents.StatusPending && row.Status != agents.StatusUpdating {
				done++
			}
		}
	}
	progress := fmt.Sprintf("%d/%d done", done, visible)
	if detected < len(rows) {
		progress = fmt.Sprintf("detecting %d/%d", detected, len(rows))
	}
	status := r.statusLine(progress, now.Sub(start), width)
	if visible == 0 {
		return []string{status}
	}
	table := r.Table(rows, width, now)
	// The cursor cannot move above the top of the screen, so a frame taller than
	// the terminal would leave a copy of itself in scrollback on every redraw.
	// The cursor's own line below the frame, the gap, and the status line need
	// three rows.
	if room := height - 3; height > 0 && len(table) > room {
		keep := max(room-1, 0)
		table = append(table[:keep:keep], fmt.Sprintf("  +%d more", len(table)-keep))
	}
	return append(table, "", status)
}

func (r *Renderer) statusLine(text string, elapsed time.Duration, width int) string {
	return r.fit([]span{{r.spinner(elapsed), cyan}, {" " + text + "  " + FormatElapsed(elapsed), ""}}, width)
}

// Draw replaces the previous frame. Lines are overwritten in place in a single
// write, with no erase first, so there is no blank moment to flicker.
func (r *Renderer) Draw(lines []string) {
	var b strings.Builder
	if r.drawn > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", r.drawn)
	}
	b.WriteByte('\r')
	for _, line := range lines {
		b.WriteString(line)
		b.WriteString("\x1b[K\n")
	}
	b.WriteString("\x1b[J")
	_, _ = io.WriteString(r.Out, b.String())
	r.drawn = len(lines)
}

// Animate redraws frame on every tick and after every apply until events is
// closed, then leaves final on screen. The cursor is hidden in between.
func Animate[E any](r *Renderer, events <-chan E, apply func(E), frame, final func() []string) {
	fmt.Fprint(r.Out, "\x1b[?25l")
	defer fmt.Fprint(r.Out, "\x1b[?25h")
	ticker := time.NewTicker(frameInterval)
	defer ticker.Stop()
	for {
		r.Draw(frame())
		select {
		case ev, ok := <-events:
			if !ok {
				r.Draw(final())
				return
			}
			apply(ev)
		case <-ticker.C:
		}
	}
}

// Spin shows a status line while work runs, then removes it.
func (r *Renderer) Spin(text string, work func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		work()
	}()
	start := time.Now()
	Animate(r, done, func(struct{}) {}, func() []string {
		width, _ := r.Size()
		return []string{r.statusLine(text, time.Since(start), width-1)}
	}, func() []string { return nil })
}
