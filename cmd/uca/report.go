// Terminal report: what a person sees once the live dashboard has settled.
// Pipes get the line-oriented output in print.go instead, and share the logs and
// failure blocks below.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/ui"
	"github.com/mattn/go-runewidth"
)

type report struct {
	out         io.Writer
	style       ui.Style
	width       int // 0 means unlimited
	opts        options
	unknown     []string
	interrupted bool
}

func newReport(ctx context.Context, opts options, unknown []string) report {
	r := ui.NewRenderer(os.Stdout)
	return report{out: os.Stdout, style: r.Style, width: r.Width(), opts: opts, unknown: unknown, interrupted: ctx.Err() != nil}
}

// update prints everything that belongs below the finished dashboard table.
func (r report) update(results []result, elapsed time.Duration) {
	counts := map[agents.Status]int{}
	missing := []string{}
	for _, res := range results {
		if status := outcome(res); status == agents.StatusSkipped {
			missing = append(missing, res.Agent.Name)
		} else {
			counts[status]++
		}
	}
	if len(counts) > 0 {
		fmt.Fprintln(r.out)
	}
	switch {
	case r.opts.Explain:
		r.explain(updateDetails(results))
	case r.opts.DryRun:
		r.commands(results)
	}
	r.logs(results)
	r.failures(results)

	suffix := ""
	if r.opts.DryRun {
		suffix = "; nothing was run"
	} else if took := ui.FormatElapsed(elapsed); took != "" {
		suffix = " in " + took
	}
	r.summary(counts, []tally{
		{agents.StatusUpdated, "updated", ui.Green},
		{agents.StatusDryRun, "planned", ui.Magenta},
		{ui.StatusUnreadable, "unknown", ""},
		{agents.StatusUnchanged, "unchanged", ""},
		{agents.StatusFailed, "failed", ui.Red},
		{ui.StatusUnknown, "timed out", ""},
		{ui.StatusCanceled, "canceled", ""},
		{ui.StatusManual, "manual", ""},
	}, suffix)
	if counts[ui.StatusUnreadable] > 0 && !r.interrupted {
		r.labeled("", "unknown:", "the update ran, but the agent no longer reports a version")
	}
	if counts[ui.StatusUnknown] > 0 {
		r.labeled("", "timeout:", timeoutHelp)
	}
	r.footer(missing)
}

func (r report) check(results []checkResult) {
	counts := map[agents.Status]int{}
	undetected := 0
	missing := []string{}
	details := make([]detail, 0, len(results))
	rows := make([]ui.Row, 0, len(results))
	for _, res := range results {
		details = append(details, detail{name: res.Agent.Name, method: res.Method, text: res.Explain})
		row := ui.Row{Name: res.Agent.Name, Status: agents.Status(res.State), Before: res.Current, Visible: true}
		switch {
		case res.Reason == agents.ReasonCanceled:
			row.Status = ui.StatusCanceled
		case res.undetected():
			row.Note = timeoutNote
			undetected++
		case res.Reason == agents.ReasonManualInstall:
			row.Status = ui.StatusManual
			row.Note = manualNote
		case res.State == checkMissing:
			// Kept as a hidden row so columns match the update table.
			row.Visible = false
			missing = append(missing, res.Agent.Name)
		case res.State == checkOutdated:
			row.After = res.Latest
		case res.Current == "":
			row.Before = noVersion
		}
		if row.Visible {
			counts[row.Status]++
		}
		rows = append(rows, row)
	}
	for _, line := range r.style.Table(rows, r.width, time.Time{}) {
		fmt.Fprintln(r.out, line)
	}
	if len(counts) > 0 {
		fmt.Fprintln(r.out)
	}
	if r.opts.Explain {
		r.explain(details)
	}
	r.summary(counts, []tally{
		{ui.StatusOutdated, "outdated", ui.Magenta},
		{ui.StatusUpToDate, "up-to-date", ""},
		{ui.StatusUnknown, "unknown", ""},
		{ui.StatusCanceled, "canceled", ""},
		{ui.StatusManual, "manual", ""},
	}, "")
	if undetected > 0 {
		r.labeled("", "timeout:", timeoutHelp)
	}
	if counts[ui.StatusUnknown] > undetected && !r.interrupted {
		r.labeled("", "unknown:", "latest version not available; uca still runs the updater")
	}
	r.footer(missing)
}

// commands lists what a dry run would execute and which agents each command
// covers: side by side when that fits, else with the agents as a shell comment
// above. Commands are never wrapped, so either way they can be copied.
func (r report) commands(results []result) {
	steps := planSteps(results)
	if len(steps) == 0 {
		return
	}
	names := make([]string, len(steps))
	nameW, commandW := 0, 0
	for i, step := range steps {
		names[i] = strings.Join(step.names, ", ")
		nameW = max(nameW, runewidth.StringWidth(names[i]))
		commandW = max(commandW, runewidth.StringWidth(step.cmd))
	}
	fmt.Fprintln(r.out, r.style.Paint(ui.Bold, "Would run"))
	for i, step := range steps {
		if 2+nameW+2+commandW <= r.width {
			fmt.Fprintf(r.out, "  %s  %s\n", runewidth.FillRight(names[i], nameW), step.cmd)
		} else {
			fmt.Fprintf(r.out, "  %s\n  %s\n", r.style.Paint(ui.Quiet, "# "+names[i]), step.cmd)
		}
	}
	fmt.Fprintln(r.out)
}

// detail is one agent's --explain entry. command is what a dry run would do.
type detail struct {
	name    string
	method  agents.Kind
	text    string
	command string
}

func updateDetails(results []result) []detail {
	details := make([]detail, 0, len(results))
	leader := map[string]string{}
	for _, res := range results {
		d := detail{name: res.Agent.Name, method: res.Method, text: res.Explain}
		if res.Status == agents.StatusDryRun {
			if first, ok := leader[res.UpdateCmd]; ok {
				d.command = "(same command as " + first + ")"
			} else {
				leader[res.UpdateCmd] = res.Agent.Name
				d.command = "$ " + res.UpdateCmd
			}
		}
		details = append(details, d)
	}
	return details
}

// plainDetails sets logs and failures apart from the lines around them in piped
// output.
func (r report) plainDetails(results []result) {
	var b strings.Builder
	inner := r
	inner.out = &b
	inner.logs(results)
	inner.failures(results)
	if b.Len() > 0 {
		fmt.Fprint(r.out, "\n"+b.String())
	}
}

// explain shows, per agent, how it was found and what a dry run would execute.
func (r report) explain(entries []detail) {
	nameW, methodW := 0, 0
	for _, d := range entries {
		nameW = max(nameW, runewidth.StringWidth(d.name))
		methodW = max(methodW, len(d.method))
	}
	fmt.Fprintln(r.out, r.style.Paint(ui.Bold, "How each agent was found"))
	indent := 2 + nameW + 2 + methodW + 2
	for _, d := range entries {
		fmt.Fprintf(r.out, "  %s  %-*s  %s\n", runewidth.FillRight(d.name, nameW), methodW, d.method, ui.Wrap(d.text, indent, r.width))
		if d.command != "" {
			fmt.Fprintf(r.out, "%*s%s\n", indent, "", d.command)
		}
	}
	fmt.Fprintln(r.out)
}

// logs prints full command output for -v. Agents updated by one command share
// one entry.
func (r report) logs(results []result) {
	if !r.opts.Verbose || r.opts.DryRun {
		return
	}
	type entry struct {
		names []string
		log   string
	}
	entries := []*entry{}
	index := map[string]*entry{}
	for _, res := range results {
		log := strings.TrimSpace(ui.CleanText(res.Log))
		ran := res.Status == agents.StatusUpdated || res.Status == agents.StatusFailed
		if !ran && log == "" {
			continue
		}
		key := res.UpdateCmd + "\n" + string(res.Status) + "\n" + log
		if index[key] == nil {
			index[key] = &entry{log: log}
			entries = append(entries, index[key])
		}
		index[key].names = append(index[key].names, res.Agent.Name)
	}
	for _, e := range entries {
		if e.log == "" {
			e.log = "(no output)"
		}
		fmt.Fprintf(r.out, "%s\n%s\n\n", r.style.Paint(ui.Bold, "==> "+strings.Join(e.names, ", ")), e.log)
	}
}

// failures explains each failed update in a few lines: what broke, what to do,
// the command to try by hand, and how to see everything it printed.
func (r report) failures(results []result) {
	for _, res := range results {
		if outcome(res) != agents.StatusFailed {
			continue
		}
		fmt.Fprintf(r.out, "%s %s\n", r.style.Glyph(agents.StatusFailed), r.style.Paint(ui.Bold, res.Agent.Name+" failed: "+res.Reason))
		fields := []struct{ label, text string }{{"cause", res.Cause}, {"hint", res.Hint}}
		for _, field := range fields {
			if field.text != "" {
				fmt.Fprintf(r.out, "  %-7s  %s\n", field.label, ui.Wrap(field.text, 11, r.width))
			}
		}
		fmt.Fprintf(r.out, "  %-7s  %s\n", "command", res.FailedCmd)
		if !r.opts.Verbose {
			fmt.Fprintf(r.out, "  %-7s  uca -v --only %s\n", "details", quoteArg(res.Agent.Name))
		}
		fmt.Fprintln(r.out)
	}
}

// tally is one count in the closing summary line.
type tally struct {
	status agents.Status
	label  string
	color  string
}

func (r report) summary(counts map[agents.Status]int, order []tally, suffix string) {
	parts := []string{}
	for _, t := range order {
		if n := counts[t.status]; n > 0 {
			parts = append(parts, r.style.Paint(t.color, fmt.Sprintf("%d %s", n, t.label)))
		}
	}
	if len(parts) == 0 {
		return
	}
	line := strings.Join(parts, ", ") + suffix
	if r.interrupted {
		line = "Interrupted: " + line
	}
	fmt.Fprintln(r.out, line)
}

func (r report) footer(missing []string) {
	if len(missing) > 0 {
		r.labeled(ui.Quiet, "not installed:", strings.Join(missing, ", "))
	}
	if len(r.unknown) > 0 {
		r.labeled("", "unknown agents:", strings.Join(r.unknown, ", ")+" (uca --help lists valid names)")
	}
}

func (r report) labeled(color, label, text string) {
	for line := range strings.SplitSeq(label+" "+ui.Wrap(text, len(label)+1, r.width), "\n") {
		fmt.Fprintln(r.out, r.style.Paint(color, line))
	}
}
