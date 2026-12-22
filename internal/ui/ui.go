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
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"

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
	// StatusUnreadable is an update after which the agent reports no version.
	StatusUnreadable agents.Status = "unreadable"
)

// SGR codes. Yellow washes out on white, blue disappears on black, and bright
// black is invisible in Solarized, so none of them is used. Text that must be
// read stays in the terminal's own foreground color. Bold is never combined with
// a color: many terminals then switch to the bright palette, which is pale on
// white.
const (
	Bold    = "1"
	Red     = "31"
	Green   = "32"
	Magenta = "35"
	cyan    = "36"
	// Quiet is for text that only matters when looked for. This is the one fixed
	// gray that reads about equally well on white and on black (4.5:1 on both);
	// SGR "faint" drops to about 3:1 on light themes.
	Quiet = "38;5;243"
)

const frameInterval = 120 * time.Millisecond

// look is how one status appears: glyph, ASCII fallback, word, and color.
type look struct{ glyph, ascii, label, color string }

var looks = map[agents.Status]look{
	agents.StatusPending:   {"·", ".", "pending", Quiet},
	agents.StatusUpdating:  {"", "", "updating", cyan},
	agents.StatusUpdated:   {"✓", "+", "updated", Green},
	agents.StatusUnchanged: {"=", "=", "unchanged", Quiet},
	agents.StatusFailed:    {"✗", "x", "failed", Red},
	agents.StatusDryRun:    {"~", "~", "planned", Magenta},
	StatusManual:           {"○", "o", "manual", ""},
	StatusCanceled:         {"-", "-", "canceled", ""},
	StatusOutdated:         {"↑", "^", "outdated", Magenta},
	StatusUpToDate:         {"=", "=", "up-to-date", Quiet},
	StatusUnknown:          {"?", "?", "unknown", Quiet},
	StatusUnreadable:       {"?", "?", "unknown", ""},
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
	Note     string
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
		row.Note = ev.Note
		row.Duration = ev.Duration
	}
}

// Style is what the terminal can display. The zero value is plain ASCII.
type Style struct {
	Emphasis bool // bold; not a color, so NO_COLOR keeps it
	Color    bool
	Grays    bool // the 256-color palette, needed for Quiet
	Unicode  bool
}

// DetectStyle reads terminal capabilities from the environment.
func DetectStyle() Style {
	color := os.Getenv("NO_COLOR") == "" && !IsDumb()
	return Style{
		Emphasis: !IsDumb(),
		Color:    color,
		Grays:    color && (strings.Contains(os.Getenv("TERM"), "256color") || os.Getenv("COLORTERM") != ""),
		Unicode:  shouldUseUnicode(),
	}
}

// IsDumb reports whether the terminal understands no escape sequences at all.
func IsDumb() bool {
	t := strings.ToLower(os.Getenv("TERM"))
	// Windows consoles do not set TERM.
	return t == "dumb" || t == "" && runtime.GOOS != "windows"
}

// Paint wraps text in an SGR code the terminal supports.
func (s Style) Paint(code, text string) string {
	enabled := s.Color
	switch code {
	case "":
		enabled = false
	case Bold:
		enabled = s.Emphasis
	case Quiet:
		enabled = s.Grays
	}
	if !enabled || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

// Label returns the word shown for a status.
func Label(status agents.Status) string { return looks[status].label }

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
		spans[i].text = SingleLine(spans[i].text)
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

// CleanText makes captured command output safe to print anywhere: no escape
// sequences, no other control characters, and a carriage return, which would
// overwrite the line, starts a new one instead.
func CleanText(s string) string {
	s = strings.ReplaceAll(version.StripANSI(s), "\r\n", "\n")
	return strings.Map(func(ch rune) rune {
		switch {
		case ch == '\r':
			return '\n'
		case ch != '\n' && ch != '\t' && unicode.IsControl(ch):
			return -1
		}
		return ch
	}, s)
}

// SingleLine is CleanText for a table cell: a newline or tab in agent output
// would break the cursor math.
func SingleLine(s string) string {
	return strings.NewReplacer("\n", " ", "\t", " ").Replace(CleanText(s))
}

// Table renders the visible rows with every column aligned: glyph, name,
// status, elapsed time, version change, note. Widths are chosen so that live
// frames hold still: names are measured across all rows, status and time reserve
// their widest value up front, and the variable-width versions come last.
func (s Style) Table(rows []Row, width int, now time.Time) []string {
	nameW, timeW := 0, 0
	labelW := len(looks[StatusUpToDate].label)
	for _, row := range rows {
		nameW = max(nameW, runewidth.StringWidth(row.Name))
		if row.Visible && (row.Status == agents.StatusUpdating || row.Duration > 0) {
			timeW = len("59.9s")
		}
	}

	// On a narrow terminal the new version matters more than the time.
	if width > 0 && 2+nameW+2+labelW+2+timeW+2+len("0.178.1 -> 0.179.0") > width {
		timeW = 0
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
			{runewidth.FillRight(row.Name, nameW), Bold}, {"  ", ""},
			{lk.label, lk.color}, {strings.Repeat(" ", labelW-len(lk.label)+2), ""},
		}
		if timeW > 0 {
			spans = append(spans, span{fmt.Sprintf("%*s", timeW, rowElapsed(row, now)), Quiet}, span{"  ", ""})
		}
		from, to := version.Change(row.Before, row.After)
		switch {
		case from == to || to == "":
			spans = append(spans, span{from, ""})
		default:
			if from == "" {
				from = "unknown"
			}
			shared := sharedPrefix(from, to)
			spans = append(spans, span{from, ""}, span{" -> ", Quiet}, span{to[:shared], ""}, span{to[shared:], lk.color})
		}
		if row.Note != "" {
			spans = append(spans, span{"  " + row.Note, Quiet})
		}
		lines = append(lines, s.fit(spans, width))
	}
	return lines
}

// rowElapsed is blank until a row starts, and a dash when it finished without
// running anything.
func rowElapsed(row Row, now time.Time) string {
	switch row.Status {
	case agents.StatusPending:
		return ""
	case agents.StatusUpdating:
		return FormatElapsed(now.Sub(row.Start))
	}
	if elapsed := FormatElapsed(row.Duration); elapsed != "" {
		return elapsed
	}
	return "-"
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

// FormatElapsed renders a duration in at most five cells. Anything that would
// print as "0.0s" is blank: nothing ran.
func FormatElapsed(d time.Duration) string {
	switch {
	case d < 50*time.Millisecond:
		return ""
	case d < 59950*time.Millisecond: // above this, %.1f would print "60.0s"
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	total := int(d.Round(time.Second).Seconds())
	switch {
	case total < 600:
		return fmt.Sprintf("%dm%02ds", total/60, total%60)
	case total < 3600:
		return fmt.Sprintf("%dm", total/60)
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
// Zero width means unlimited.
func Wrap(text string, indent, width int) string {
	var b strings.Builder
	col := indent
	for i, word := range strings.Fields(SingleLine(text)) {
		w := runewidth.StringWidth(word)
		switch {
		case i == 0:
		case width > 0 && col+1+w > width:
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

// Width returns the live terminal width, so a resize mid-run is picked up by the
// next frame.
func (r *Renderer) Width() int {
	if w, _, err := term.GetSize(int(r.Out.Fd())); err == nil && w > 0 {
		return w
	}
	if w, err := strconv.Atoi(strings.TrimSpace(os.Getenv("COLUMNS"))); err == nil && w > 0 {
		return w
	}
	return 80
}

// LineWidth is the room for text in a redrawn line. Writing the last column
// leaves the cursor in a pending-wrap state where erase-to-end-of-line would eat
// the character just written.
func (r *Renderer) LineWidth() int { return max(r.Width()-1, 1) }

// height is 0 when unknown.
func (r *Renderer) height() int {
	_, h, err := term.GetSize(int(r.Out.Fd()))
	if err != nil {
		return 0
	}
	return h
}

// Frame builds one live frame: the table, then a status line that stays next to
// the cursor. The table waits until every agent has been looked for, so rows
// never appear between others or push them down.
func (r *Renderer) Frame(rows []Row, start time.Time, detected int) []string {
	now := time.Now()
	width, height := r.LineWidth(), r.height()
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
	// The cursor cannot move above the top of the screen, so a frame taller than
	// the terminal would leave a copy of itself in scrollback on every redraw.
	// The gap, the status line, and the cursor's own line need three rows, and
	// "+N more" a fourth.
	if detected < len(rows) || visible == 0 || height > 0 && height < 4 {
		return []string{status}
	}
	table := r.Table(rows, width, now)
	if room := height - 3; height > 0 && len(table) > room {
		more := fmt.Sprintf("  +%d more", len(table)-room+1)
		table = append(table[:room-1:room-1], r.fit([]span{{more, Quiet}}, width))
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
		return []string{r.statusLine(text, time.Since(start), r.LineWidth())}
	}, func() []string { return nil })
}
