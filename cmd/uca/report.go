// Terminal report: what a person sees once the live dashboard has settled.
// Pipes get the line-oriented output in print.go instead.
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
	width       int
	opts        options
	unknown     []string
	interrupted bool
}

func newReport(ctx context.Context, opts options, unknown []string) report {
	r := ui.NewRenderer(os.Stdout)
	width, _ := r.Size()
	return report{out: os.Stdout, style: r.Style, width: width, opts: opts, unknown: unknown, interrupted: ctx.Err() != nil}
}

// update prints everything that belongs below the finished dashboard table.
func (r report) update(results []result, elapsed time.Duration) {
	counts := map[agents.Status]int{}
	missing := []string{}
	details := make([]detail, 0, len(results))
	for _, res := range results {
		details = append(details, detail{res.Agent.Name, res.Method, res.Explain})
		switch {
		case res.Status == agents.StatusSkipped && res.Reason == agents.ReasonManualInstall:
			counts[ui.StatusManual]++
		case res.Status == agents.StatusSkipped:
			missing = append(missing, res.Agent.Name)
		case res.Status == agents.StatusFailed && res.Reason == agents.ReasonCanceled:
			counts[ui.StatusCanceled]++
		default:
			counts[res.Status]++
		}
	}
	if len(counts) > 0 {
		fmt.Fprintln(r.out)
	}
	if r.opts.DryRun {
		r.commands(results)
	}
	if r.opts.Explain {
		r.details(details)
	}
	if r.opts.Verbose && !r.opts.DryRun {
		printLogs(results, r.opts)
		fmt.Fprintln(r.out)
	}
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
		{agents.StatusUnchanged, "unchanged", ""},
		{agents.StatusFailed, "failed", ui.Red},
		{ui.StatusCanceled, "canceled", ui.Red},
		{ui.StatusManual, "manual", ""},
	}, suffix)
	r.footer(missing)
}

func (r report) check(results []checkResult) {
	counts := map[agents.Status]int{}
	missing := []string{}
	details := make([]detail, 0, len(results))
	rows := make([]ui.Row, 0, len(results))
	for _, res := range results {
		details = append(details, detail{res.Agent.Name, res.Method, res.Explain})
		if res.State == checkMissing && res.Reason != agents.ReasonManualInstall {
			missing = append(missing, res.Agent.Name)
			continue
		}
		row := ui.Row{Name: res.Agent.Name, Status: agents.Status(res.State), Before: res.Current, Visible: true}
		switch res.State {
		case checkOutdated:
			row.After = res.Latest
		case checkMissing:
			row.Status = ui.StatusManual
			row.Note = "no supported updater found"
		}
		counts[row.Status]++
		rows = append(rows, row)
	}
	for _, line := range r.style.Table(rows, r.width, time.Time{}) {
		fmt.Fprintln(r.out, line)
	}
	if len(rows) > 0 {
		fmt.Fprintln(r.out)
	}
	if r.opts.Explain {
		r.details(details)
	}
	r.summary(counts, []tally{
		{ui.StatusOutdated, "outdated", ui.Magenta},
		{ui.StatusUpToDate, "up-to-date", ""},
		{ui.StatusUnknown, "unknown", ""},
		{ui.StatusManual, "manual", ""},
	}, "")
	if counts[ui.StatusUnknown] > 0 {
		r.labeled("unknown:", "latest version not available; uca still runs the updater")
	}
	r.footer(missing)
}

// commands lists what a dry run would execute, unwrapped so it can be copied.
func (r report) commands(results []result) {
	steps := planSteps(results)
	if len(steps) == 0 {
		return
	}
	fmt.Fprintln(r.out, r.style.Bold("Would run"))
	for _, step := range steps {
		fmt.Fprintf(r.out, "  %s\n", step.cmd)
	}
	fmt.Fprintln(r.out)
}

// detail is one agent's --explain entry.
type detail struct {
	name   string
	method agents.Kind
	text   string
}

func (r report) details(entries []detail) {
	nameW, methodW := 0, 0
	for _, d := range entries {
		nameW = max(nameW, runewidth.StringWidth(d.name))
		methodW = max(methodW, len(d.method))
	}
	fmt.Fprintln(r.out, r.style.Bold("Detection"))
	indent := 2 + nameW + 2 + methodW + 2
	for _, d := range entries {
		fmt.Fprintf(r.out, "  %s  %-*s  %s\n", runewidth.FillRight(d.name, nameW), methodW, d.method, ui.Wrap(d.text, indent, r.width))
	}
	fmt.Fprintln(r.out)
}

// failures explains each failed update in a few lines: what broke, what to do,
// and the command to try by hand. The rest of the output is one -v away.
func (r report) failures(results []result) {
	failed := false
	for _, res := range results {
		if res.Status != agents.StatusFailed || res.Reason == agents.ReasonCanceled {
			continue
		}
		failed = true
		fmt.Fprintf(r.out, "%s %s\n", r.style.Glyph(agents.StatusFailed), r.style.Bold(res.Agent.Name+" failed: "+res.Reason))
		for _, field := range []struct{ label, text string }{{"cause", res.Cause}, {"hint", res.Hint}} {
			if field.text != "" {
				fmt.Fprintf(r.out, "  %-7s  %s\n", field.label, ui.Wrap(field.text, 11, r.width))
			}
		}
		fmt.Fprintf(r.out, "  %-7s  %s\n\n", "command", res.FailedCmd)
	}
	if failed && !r.opts.Verbose {
		fmt.Fprintf(r.out, "Rerun with -v for full output.\n\n")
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
		r.labeled("not installed:", strings.Join(missing, ", "))
	}
	if len(r.unknown) > 0 {
		r.labeled("unknown agents:", strings.Join(r.unknown, ", ")+" (uca --help lists valid names)")
	}
}

func (r report) labeled(label, text string) {
	fmt.Fprintf(r.out, "%s %s\n", label, ui.Wrap(text, len(label)+1, r.width))
}
