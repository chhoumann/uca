// --check mode: compare installed versions against latest without updating.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/detect"
	"github.com/chhoumann/uca/internal/version"
	"github.com/mattn/go-runewidth"
)

type checkState string

const (
	checkUpToDate checkState = "up-to-date"
	checkOutdated checkState = "outdated"
	checkUnknown  checkState = "unknown"
	checkMissing  checkState = "missing"
)

type checkResult struct {
	Agent   agents.Agent
	Method  agents.Kind
	State   checkState
	Current string
	Latest  string
	Reason  string
	Explain string
}

// undetected reports whether time ran out before it was clear how the agent was
// installed. With a method, only its latest version is unknown.
func (r checkResult) undetected() bool {
	return r.Reason == agents.ReasonTimeout && r.Method == ""
}

// compareVersions decides an agent's check state. It treats "current >= latest"
// as up-to-date (so a build that is newer than the published latest is not
// falsely flagged) and only "current strictly older than latest" as outdated.
func compareVersions(current, latest string) checkState {
	if strings.TrimSpace(latest) == "" {
		return checkUnknown
	}
	curToken, ok := version.ExtractToken(current)
	if !ok {
		return checkUnknown
	}
	latToken, ok := version.ExtractToken(latest)
	if !ok {
		latToken = latest
	}
	if version.Compare(curToken, latToken) < 0 {
		return checkOutdated
	}
	return checkUpToDate
}

// runCheck resolves every selected agent and compares its installed version to
// the latest available one, without changing anything. Lookups run concurrently
// under the caller's context.
func runCheck(ctx context.Context, selected []agents.Agent, env *detect.Env) []checkResult {
	results := make([]checkResult, len(selected))
	var wg sync.WaitGroup
	for i, agent := range selected {
		wg.Go(func() {
			resolved, current := resolveWithVersion(ctx, agent, env)
			res := checkResult{Agent: agent, Method: resolved.Method, Explain: resolved.Detail}
			if resolved.Cmd == nil {
				res.State = checkMissing
				res.Reason = resolved.Reason
				switch {
				case errors.Is(ctx.Err(), context.Canceled) || resolved.Reason == agents.ReasonCanceled:
					// The user interrupted detection, so its verdict means nothing.
					res.State = checkUnknown
					res.Reason = agents.ReasonCanceled
				case res.Reason == agents.ReasonTimeout:
					res.State = checkUnknown
				case res.Reason == "":
					res.Reason = agents.ReasonMissing
				}
				results[i] = res
				return
			}
			res.Latest = resolved.Latest(ctx, env)
			res.Current = <-current
			res.State = compareVersions(res.Current, res.Latest)
			if res.State == checkUnknown {
				switch {
				case errors.Is(ctx.Err(), context.Canceled):
					res.Reason = agents.ReasonCanceled
				case errors.Is(ctx.Err(), context.DeadlineExceeded):
					res.Reason = agents.ReasonTimeout
				}
			}
			results[i] = res
		})
	}
	wg.Wait()
	return results
}

func hasOutdated(results []checkResult) bool {
	for _, res := range results {
		if res.State == checkOutdated {
			return true
		}
	}
	return false
}

func printCheck(results []checkResult, unknown []string, opts options) {
	nameWidth := 0
	for _, res := range results {
		nameWidth = max(nameWidth, runewidth.StringWidth(res.Agent.Name))
	}
	upToDate, outdated, unknownCnt, missing := []string{}, []string{}, []string{}, []string{}
	for _, res := range results {
		var detail string
		switch res.State {
		case checkOutdated:
			detail = fmt.Sprintf("outdated (%s)", versionChange(res.Current, res.Latest))
			outdated = append(outdated, res.Agent.Name)
		case checkUpToDate:
			detail = fmt.Sprintf("up-to-date (%s)", versionChange(res.Current, res.Current))
			upToDate = append(upToDate, res.Agent.Name)
		case checkMissing:
			detail = res.Reason
			if detail == "" {
				detail = agents.ReasonMissing
			}
			missing = append(missing, res.Agent.Name)
		default: // unknown
			detail = fmt.Sprintf("unknown (%s)", versionChange(res.Current, res.Current))
			if res.undetected() {
				detail = fmt.Sprintf("unknown (%s)", res.Reason)
			}
			unknownCnt = append(unknownCnt, res.Agent.Name)
		}
		if opts.Quiet {
			continue
		}
		if opts.Explain && res.Method != "" {
			detail = fmt.Sprintf("%s [%s]", detail, res.Method)
		}
		fmt.Fprintf(os.Stdout, "%s  %s\n", runewidth.FillRight(res.Agent.Name, nameWidth), detail)
	}
	printSummaryLine("outdated", outdated)
	printSummaryLine("up-to-date", upToDate)
	printSummaryLine("unknown", unknownCnt)
	printSummaryLine("missing", missing)
	if len(unknown) > 0 {
		printSummaryLine("skipped (unknown)", unknown)
	}
}

type jsonCheckAgent struct {
	Name    string      `json:"name"`
	Method  agents.Kind `json:"method,omitempty"`
	State   string      `json:"state"`
	Current string      `json:"current,omitempty"`
	Latest  string      `json:"latest,omitempty"`
	Reason  string      `json:"reason,omitempty"`
	Explain string      `json:"explain,omitempty"`
}

type jsonCheckReport struct {
	Agents       []jsonCheckAgent `json:"agents"`
	UnknownNames []string         `json:"unknownNames,omitempty"`
	Summary      map[string]int   `json:"summary"`
}

func buildCheckReport(results []checkResult, unknown []string) jsonCheckReport {
	report := jsonCheckReport{
		Agents:       make([]jsonCheckAgent, 0, len(results)),
		UnknownNames: unknown,
		Summary:      map[string]int{},
	}
	for _, res := range results {
		report.Agents = append(report.Agents, jsonCheckAgent{
			Name:    res.Agent.Name,
			Method:  res.Method,
			State:   string(res.State),
			Current: res.Current,
			Latest:  res.Latest,
			Reason:  res.Reason,
			Explain: res.Explain,
		})
		report.Summary[string(res.State)]++
	}
	return report
}
