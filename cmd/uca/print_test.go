package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/chhoumann/uca/internal/agents"
)

func TestDryRunPlanLinesGroupsBatch(t *testing.T) {
	batch := "bun add -g @openai/codex@latest opencode-ai@latest"
	results := []result{
		{Agent: agents.Agent{Name: "claude"}, Status: agents.StatusDryRun, UpdateCmd: "claude update"},
		{Agent: agents.Agent{Name: "codex"}, Status: agents.StatusDryRun, UpdateCmd: batch},
		{Agent: agents.Agent{Name: "gemini"}, Status: agents.StatusSkipped, Reason: agents.ReasonMissing},
		{Agent: agents.Agent{Name: "opencode"}, Status: agents.StatusDryRun, UpdateCmd: batch},
	}
	lines := dryRunPlanLines(results)
	want := []string{
		"claude: claude update",
		"codex, opencode: " + batch,
		"gemini: skipped (missing)",
	}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("dryRunPlanLines() =\n%#v\nwant\n%#v", lines, want)
	}
}

func TestBuildReport(t *testing.T) {
	results := []result{
		{Agent: agents.Agent{Name: "claude"}, Method: "native", Status: agents.StatusUpdated, Before: "1", After: "2", Duration: 8 * time.Second, UpdateCmd: "claude update"},
		{Agent: agents.Agent{Name: "codex"}, Method: "bun", Status: agents.StatusUnchanged, Before: "1", After: "1"},
		{Agent: agents.Agent{Name: "gemini"}, Status: agents.StatusSkipped, Reason: "missing"},
		{Agent: agents.Agent{Name: "amp"}, Method: "native", Status: agents.StatusDryRun, Before: "1", After: "1", UpdateCmd: "amp update", Explain: "binary amp found"},
		{Agent: agents.Agent{Name: "droid"}, Method: "native", Status: agents.StatusFailed, Reason: "timeout"},
	}
	rep := buildReport(results, []string{"bogus"}, options{})

	wantSummary := map[string]int{"updated": 1, "unchanged": 1, "skipped": 1, "dry-run": 1, "failed": 1}
	if !reflect.DeepEqual(rep.Summary, wantSummary) {
		t.Fatalf("summary = %#v, want %#v", rep.Summary, wantSummary)
	}
	if !reflect.DeepEqual(rep.UnknownNames, []string{"bogus"}) {
		t.Fatalf("unknownNames = %#v, want [bogus]", rep.UnknownNames)
	}
	// dry-run reason is cleared (redundant with status); explain is surfaced.
	var dryAgent jsonAgentResult
	for _, a := range rep.Agents {
		if a.Name == "amp" {
			dryAgent = a
		}
	}
	if dryAgent.Status != "dry-run" || dryAgent.Reason != "" {
		t.Fatalf("dry-run agent = %+v, want status=dry-run reason=''", dryAgent)
	}
	if dryAgent.Explain != "binary amp found" {
		t.Fatalf("dry-run agent explain = %q, want 'binary amp found'", dryAgent.Explain)
	}
	// duration is rounded to whole seconds.
	for _, a := range rep.Agents {
		if a.Name == "claude" && a.DurationSeconds != 8 {
			t.Fatalf("claude durationSeconds = %d, want 8", a.DurationSeconds)
		}
	}
}

func TestJSONStatus(t *testing.T) {
	tests := []struct {
		name string
		res  result
		want string
	}{
		{name: "dry-run", res: result{Status: agents.StatusDryRun}, want: "dry-run"},
		{name: "updated", res: result{Status: agents.StatusUpdated}, want: "updated"},
		{name: "unchanged", res: result{Status: agents.StatusUnchanged}, want: "unchanged"},
		{name: "skipped", res: result{Status: agents.StatusSkipped, Reason: "missing"}, want: "skipped"},
		{name: "failed", res: result{Status: agents.StatusFailed}, want: "failed"},
		{name: "empty", res: result{}, want: "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := jsonStatus(tt.res); got != tt.want {
				t.Fatalf("jsonStatus(%+v) = %q, want %q", tt.res, got, tt.want)
			}
		})
	}
}

func TestFormatResult(t *testing.T) {
	agent := agents.Agent{Name: "amp"}
	for _, tc := range []struct {
		res  result
		want string
	}{
		{result{Status: agents.StatusUpdated, Before: "1.0.0", After: "1.1.0", Duration: 1900 * time.Millisecond}, "amp: updated 1.0.0 -> 1.1.0 (1.9s)"},
		{result{Status: agents.StatusUnchanged, Before: "1.0.0", After: "1.0.0"}, "amp: unchanged 1.0.0"},
		{result{Status: agents.StatusFailed, Reason: "exit 3", Before: "1.0.0", After: "1.0.0", Duration: time.Second}, "amp: failed (exit 3) 1.0.0 (1.0s)"},
		{result{Status: agents.StatusSkipped, Reason: agents.ReasonMissing}, "amp: skipped (missing)"},
		{result{Status: agents.StatusUpdated, Before: "1.0.0", Duration: time.Second}, "amp: unknown 1.0.0 -> unknown (1.0s)"},
		{result{Status: agents.StatusUpdated, Duration: time.Second}, "amp: updated version unknown (1.0s)"},
	} {
		tc.res.Agent = agent
		if got := formatResult(tc.res); got != tc.want {
			t.Errorf("formatResult() = %q, want %q", got, tc.want)
		}
	}
}

// The JSON shape is a public contract: field names, order, types, and which
// fields are omitted when empty.
func TestJSONSchemaIsStable(t *testing.T) {
	update := buildReport([]result{
		{Agent: agents.Agent{Name: "claude"}, Method: agents.KindNative, Status: agents.StatusUpdated, Before: "2.1.353 (Claude Code)", After: "2.1.354 (Claude Code)", Duration: 1900 * time.Millisecond, UpdateCmd: "claude update", Explain: "why"},
		{Agent: agents.Agent{Name: "droid"}, Method: agents.KindNpm, Status: agents.StatusFailed, Reason: "permission", FailedCmd: "internal", Cause: "internal", Hint: "internal", Log: "internal"},
		{Agent: agents.Agent{Name: "pi"}, Status: agents.StatusSkipped, Reason: agents.ReasonMissing},
	}, []string{"bogus"}, options{DryRun: true})
	check := buildCheckReport([]checkResult{
		{Agent: agents.Agent{Name: "codex"}, Method: agents.KindNpm, State: checkOutdated, Current: "codex-cli 0.178.1", Latest: "0.179.0", Explain: "why"},
		{Agent: agents.Agent{Name: "pi"}, State: checkMissing, Reason: agents.ReasonMissing},
	}, nil)
	for _, tc := range []struct {
		name   string
		report any
		want   string
	}{
		{"update", update, `{
  "dryRun": true,
  "agents": [
    {
      "name": "claude",
      "method": "native",
      "status": "updated",
      "before": "2.1.353 (Claude Code)",
      "after": "2.1.354 (Claude Code)",
      "durationSeconds": 2,
      "updateCmd": "claude update",
      "explain": "why"
    },
    {
      "name": "droid",
      "method": "npm",
      "status": "failed",
      "reason": "permission",
      "durationSeconds": 0
    },
    {
      "name": "pi",
      "status": "skipped",
      "reason": "missing",
      "durationSeconds": 0
    }
  ],
  "unknownNames": [
    "bogus"
  ],
  "summary": {
    "failed": 1,
    "skipped": 1,
    "updated": 1
  }
}
`},
		{"check", check, `{
  "agents": [
    {
      "name": "codex",
      "method": "npm",
      "state": "outdated",
      "current": "codex-cli 0.178.1",
      "latest": "0.179.0",
      "explain": "why"
    },
    {
      "name": "pi",
      "state": "missing",
      "reason": "missing"
    }
  ],
  "summary": {
    "missing": 1,
    "outdated": 1
  }
}
`},
		{"empty", buildReport(nil, nil, options{}), "{\n  \"dryRun\": false,\n  \"agents\": [],\n  \"summary\": {}\n}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := captureStdout(t, func() {
				if err := writeJSON(tc.report); err != nil {
					t.Error(err)
				}
			})
			if got != tc.want {
				t.Fatalf("JSON changed:\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}
