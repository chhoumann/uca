// Plain-text and JSON result rendering for pipes, --quiet, and dumb terminals.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/version"
)

func cmdString(args []string) string {
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		parts = append(parts, quoteArg(arg))
	}
	return strings.Join(parts, " ")
}

func quoteArg(arg string) string {
	if strings.IndexFunc(arg, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '"' || r == '\'' }) == -1 {
		return arg
	}
	return fmt.Sprintf("%q", arg)
}

func printResults(results []result, opts options) {
	if opts.Quiet {
		return
	}
	// In dry-run, node agents under one manager share a single batch command.
	// Group them so the command prints once under all involved agents instead of
	// repeating the full batch line (with every other agent's package) per agent.
	// --explain stays per-agent because its detail differs per agent.
	if opts.DryRun && !opts.Explain {
		printDryRunPlan(results)
		return
	}
	for _, res := range results {
		fmt.Fprintln(os.Stdout, formatResult(res))
		if opts.Explain {
			if line := formatExplain(res); line != "" {
				fmt.Fprintln(os.Stdout, line)
			}
		}
	}
}

func printDryRunPlan(results []result) {
	for _, line := range dryRunPlanLines(results) {
		fmt.Fprintln(os.Stdout, line)
	}
}

// planStep is one command a dry run would execute and the agents it covers.
type planStep struct {
	names []string
	cmd   string
}

// planSteps lists the commands in order, once each: node agents under one
// manager share a single install.
func planSteps(results []result) []planStep {
	steps := []planStep{}
	index := map[string]int{}
	for _, res := range results {
		if res.Status != agents.StatusDryRun {
			continue
		}
		i, ok := index[res.UpdateCmd]
		if !ok {
			i = len(steps)
			index[res.UpdateCmd] = i
			steps = append(steps, planStep{cmd: res.UpdateCmd})
		}
		steps[i].names = append(steps[i].names, res.Agent.Name)
	}
	return steps
}

// dryRunPlanLines renders the dry-run plan, collapsing agents that share a batch
// command onto a single line (e.g. "codex, opencode, pi: bun add -g ...") so the
// batch command is shown once rather than repeated per agent.
func dryRunPlanLines(results []result) []string {
	lines := make([]string, 0, len(results))
	steps := planSteps(results)
	for _, res := range results {
		if res.Status != agents.StatusDryRun {
			lines = append(lines, formatResult(res))
			continue
		}
		// A step prints in place of the first agent it covers.
		if len(steps) > 0 && steps[0].names[0] == res.Agent.Name {
			lines = append(lines, fmt.Sprintf("%s: %s", strings.Join(steps[0].names, ", "), steps[0].cmd))
			steps = steps[1:]
		}
	}
	return lines
}

func formatResult(res result) string {
	name := res.Agent.Name
	ran := fmt.Sprintf("%s (%s)", versionChange(res.Before, res.After), fmtDuration(res.Duration))
	switch res.Status {
	case agents.StatusSkipped:
		return fmt.Sprintf("%s: skipped (%s)", name, res.Reason)
	case agents.StatusFailed:
		return fmt.Sprintf("%s: failed (%s) %s", name, res.Reason, ran)
	case agents.StatusDryRun:
		return fmt.Sprintf("%s: %s", name, res.UpdateCmd)
	case agents.StatusUpdated:
		return fmt.Sprintf("%s: %s", name, ran)
	case agents.StatusUnchanged:
		return fmt.Sprintf("%s: unchanged %s", name, ran)
	default:
		return fmt.Sprintf("%s: unknown", name)
	}
}

// versionChange renders "before -> after", or one version when nothing moved.
func versionChange(before, after string) string {
	before, after = safeVersion(version.Short(before)), safeVersion(version.Short(after))
	if before == after {
		return before
	}
	return before + " -> " + after
}

func formatExplain(res result) string {
	if strings.TrimSpace(res.Explain) == "" {
		return ""
	}
	return fmt.Sprintf("  info: %s", res.Explain)
}

type jsonAgentResult struct {
	Name            string      `json:"name"`
	Method          agents.Kind `json:"method,omitempty"`
	Status          string      `json:"status"`
	Reason          string      `json:"reason,omitempty"`
	Before          string      `json:"before,omitempty"`
	After           string      `json:"after,omitempty"`
	DurationSeconds int         `json:"durationSeconds"`
	UpdateCmd       string      `json:"updateCmd,omitempty"`
	Explain         string      `json:"explain,omitempty"`
}

type jsonReport struct {
	DryRun       bool              `json:"dryRun"`
	Agents       []jsonAgentResult `json:"agents"`
	UnknownNames []string          `json:"unknownNames,omitempty"`
	Summary      map[string]int    `json:"summary"`
}

func jsonStatus(res result) string {
	if res.Status == "" {
		return "unknown"
	}
	return string(res.Status)
}

func buildReport(results []result, unknown []string, opts options) jsonReport {
	report := jsonReport{
		DryRun:       opts.DryRun,
		Agents:       make([]jsonAgentResult, 0, len(results)),
		UnknownNames: unknown,
		Summary:      map[string]int{},
	}
	for _, res := range results {
		status := jsonStatus(res)
		report.Agents = append(report.Agents, jsonAgentResult{
			Name:            res.Agent.Name,
			Method:          res.Method,
			Status:          status,
			Reason:          res.Reason,
			Before:          res.Before,
			After:           res.After,
			DurationSeconds: int(res.Duration.Round(time.Second).Seconds()),
			UpdateCmd:       res.UpdateCmd,
			Explain:         res.Explain,
		})
		report.Summary[status]++
	}
	return report
}

func writeJSON(report any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(report)
}

func printLogs(results []result, opts options) {
	if opts.DryRun {
		return
	}
	type logGroup struct {
		names []string
		log   string
	}
	groups := map[string]*logGroup{}
	order := []string{}

	for _, res := range results {
		showVerbose := opts.Verbose && (res.Status == agents.StatusUpdated || (res.Status == agents.StatusUnchanged && strings.TrimSpace(res.Log) != ""))
		if res.Status != agents.StatusFailed && !showVerbose {
			continue
		}
		key := res.UpdateCmd + "\n" + string(res.Status) + "\n" + res.Log
		group := groups[key]
		if group == nil {
			group = &logGroup{log: res.Log}
			groups[key] = group
			order = append(order, key)
		}
		group.names = append(group.names, res.Agent.Name)
	}

	for _, key := range order {
		group := groups[key]
		printLog(strings.Join(group.names, ", "), group.log)
	}
}

func printLog(agentName, log string) {
	fmt.Fprintf(os.Stdout, "==> %s\n", agentName)
	trimmed := strings.TrimSpace(log)
	if trimmed == "" {
		fmt.Fprintln(os.Stdout, "(no output)")
		return
	}
	fmt.Fprintln(os.Stdout, trimmed)
}

func printSummary(results []result, unknown []string) {
	planned := []string{}
	updated := []string{}
	unchanged := []string{}
	skippedMissing := []string{}
	skippedCode := []string{}
	skippedManual := []string{}
	failed := []string{}

	for _, res := range results {
		switch res.Status {
		case agents.StatusDryRun:
			planned = append(planned, res.Agent.Name)
		case agents.StatusUpdated:
			updated = append(updated, res.Agent.Name)
		case agents.StatusUnchanged:
			unchanged = append(unchanged, res.Agent.Name)
		case agents.StatusSkipped:
			switch res.Reason {
			case agents.ReasonMissingCode:
				skippedCode = append(skippedCode, res.Agent.Name)
			case agents.ReasonManualInstall:
				skippedManual = append(skippedManual, res.Agent.Name)
			default:
				skippedMissing = append(skippedMissing, res.Agent.Name)
			}
		case agents.StatusFailed:
			failed = append(failed, res.Agent.Name)
		}
	}

	printSummaryLine("dry-run", planned)
	printSummaryLine("updated", updated)
	printSummaryLine("unchanged", unchanged)
	printSummaryLine("skipped (missing)", skippedMissing)
	printSummaryLine("skipped (missing vscode)", skippedCode)
	printSummaryLine("skipped (manual install)", skippedManual)
	if len(unknown) > 0 {
		printSummaryLine("skipped (unknown)", unknown)
	}
	if len(failed) > 0 {
		printSummaryLine("failed", failed)
	}
}

func printSummaryLine(label string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(os.Stdout, "%s: %s\n", label, strings.Join(items, " "))
}

func safeVersion(v string) string {
	if strings.TrimSpace(v) == "" {
		return "unknown"
	}
	return v
}

func fmtDuration(d time.Duration) string {
	seconds := int(d.Round(time.Second).Seconds())
	return fmt.Sprintf("%ds", seconds)
}

func hasFailures(results []result) bool {
	for _, res := range results {
		if res.Status == agents.StatusFailed {
			return true
		}
	}
	return false
}
