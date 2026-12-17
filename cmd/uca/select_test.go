package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/agentspec"
	"github.com/chhoumann/uca/internal/detect"
)

func TestFilterAgentsAcceptsCursorAgentAlias(t *testing.T) {
	defaults := agents.Default()

	selected, unknown := filterAgents(defaults, "agent", "")
	if len(unknown) != 0 {
		t.Fatalf("unknown = %#v, want none", unknown)
	}
	if len(selected) != 1 || selected[0].Name != "cursor" {
		t.Fatalf("--only agent selected %#v, want only cursor", agentNames(selected))
	}

	selected, unknown = filterAgents(defaults, "agent,cursor", "")
	if len(unknown) != 0 {
		t.Fatalf("unknown = %#v, want none", unknown)
	}
	if len(selected) != 1 || selected[0].Name != "cursor" {
		t.Fatalf("--only agent,cursor selected %#v, want only cursor", agentNames(selected))
	}

	selected, unknown = filterAgents(defaults, "", "agent")
	if len(unknown) != 0 {
		t.Fatalf("unknown = %#v, want none", unknown)
	}
	if hasAgentName(selected, "cursor") {
		t.Fatalf("--skip agent selected cursor in %#v", agentNames(selected))
	}

	selected, unknown = filterAgents(defaults, "agent", "cursor")
	if len(unknown) != 0 {
		t.Fatalf("unknown = %#v, want none", unknown)
	}
	if len(selected) != 0 {
		t.Fatalf("--only agent --skip cursor selected %#v, want none", agentNames(selected))
	}

	selected, unknown = filterAgents(defaults, "agent,nope", "")
	if !reflect.DeepEqual(unknown, []string{"nope"}) {
		t.Fatalf("unknown = %#v, want %#v", unknown, []string{"nope"})
	}
	if len(selected) != 1 || selected[0].Name != "cursor" {
		t.Fatalf("--only agent,nope selected %#v, want only cursor", agentNames(selected))
	}
}

func TestFilterAgentsAcceptsAntigravityAgyAlias(t *testing.T) {
	defaults := agents.Default()
	for _, only := range []string{"agy", "antigravity,agy"} {
		selected, unknown := filterAgents(defaults, only, "")
		if len(unknown) != 0 {
			t.Fatalf("--only %s unknown = %#v, want none", only, unknown)
		}
		if len(selected) != 1 || selected[0].Name != "antigravity" {
			t.Fatalf("--only %s selected %#v, want only antigravity", only, agentNames(selected))
		}
	}

	selected, unknown := filterAgents(defaults, "", "agy")
	if len(unknown) != 0 {
		t.Fatalf("unknown = %#v, want none", unknown)
	}
	if hasAgentName(selected, "antigravity") {
		t.Fatalf("--skip agy selected antigravity in %#v", agentNames(selected))
	}
}

func TestFilterAgentsUserAgentUppercaseTargetable(t *testing.T) {
	all := append(agents.Default(), agents.Agent{Name: "MyTool", Binary: "mytool"})
	selected, unknown := filterAgents(all, "mytool", "")
	if len(unknown) != 0 {
		t.Fatalf("unknown = %#v, want none", unknown)
	}
	if len(selected) != 1 || selected[0].Name != "MyTool" {
		t.Fatalf("--only mytool selected %#v, want the uppercase-named user agent", agentNames(selected))
	}
}

func TestFilterAgentsOnlyAllUnknownSelectsNone(t *testing.T) {
	defaults := agents.Default()

	// A typo where every --only entry is unknown must select ZERO agents, not all.
	selected, unknown := filterAgents(defaults, "bogus", "")
	if len(selected) != 0 {
		t.Fatalf("--only bogus selected %#v, want none", agentNames(selected))
	}
	if !reflect.DeepEqual(unknown, []string{"bogus"}) {
		t.Fatalf("--only bogus unknown = %#v, want [bogus]", unknown)
	}

	// No --only given selects everything.
	selected, _ = filterAgents(defaults, "", "")
	if len(selected) != len(defaults) {
		t.Fatalf("empty --only selected %d, want all %d", len(selected), len(defaults))
	}

	// A known + unknown mix still selects the known one.
	selected, unknown = filterAgents(defaults, "claude,bogus", "")
	if len(selected) != 1 || selected[0].Name != "claude" {
		t.Fatalf("--only claude,bogus selected %#v, want [claude]", agentNames(selected))
	}
	if !reflect.DeepEqual(unknown, []string{"bogus"}) {
		t.Fatalf("--only claude,bogus unknown = %#v, want [bogus]", unknown)
	}
}

func TestKnownAgentNamesSorted(t *testing.T) {
	got := knownAgentNames(agents.Default())
	for _, name := range []string{"amp", "claude", "codex", "cursor"} {
		if !strings.Contains(got, name) {
			t.Fatalf("knownAgentNames() = %q, missing %q", got, name)
		}
	}
	if !strings.Contains(got, "aider, amp") {
		t.Fatalf("knownAgentNames() not sorted: %q", got)
	}
	// user-defined agents appear too
	custom := append(agents.Default(), agents.Agent{Name: "zzcustom"})
	if !strings.Contains(knownAgentNames(custom), "zzcustom") {
		t.Fatal("knownAgentNames should include user-defined agents")
	}
}

func TestPrewarmNeeds(t *testing.T) {
	tests := []struct {
		name string
		in   []agents.Agent
		want agentspec.PrewarmNeeds
	}{
		{name: "empty", in: nil, want: agentspec.PrewarmNeeds{}},
		{
			name: "native only needs nothing",
			in:   []agents.Agent{{Name: "claude", Binary: "claude", Strategies: []agents.UpdateStrategy{{Kind: agents.KindNative}}}},
			want: agentspec.PrewarmNeeds{},
		},
		{
			name: "node strategy needs node",
			in:   []agents.Agent{{Name: "codex", Binary: "codex", Strategies: []agents.UpdateStrategy{{Kind: agents.KindNpm, Package: "p"}}}},
			want: agentspec.PrewarmNeeds{Node: true},
		},
		{
			name: "node and vscode strategies",
			in:   []agents.Agent{{Name: "cline", Strategies: []agents.UpdateStrategy{{Kind: agents.KindBun, Package: "p"}, {Kind: agents.KindVSCode, ExtensionID: "x.y"}}}},
			want: agentspec.PrewarmNeeds{Node: true, VSCode: true},
		},
		{
			name: "brew pip uv vscode",
			in: []agents.Agent{
				{Name: "omp", Strategies: []agents.UpdateStrategy{{Kind: agents.KindBrew, Package: "omp"}}},
				{Name: "aider", Strategies: []agents.UpdateStrategy{{Kind: agents.KindUv, Package: "a"}, {Kind: agents.KindPip, Package: "a"}}},
				{Name: "roocode", Strategies: []agents.UpdateStrategy{{Kind: agents.KindVSCode, ExtensionID: "r.r"}}},
			},
			want: agentspec.PrewarmNeeds{Brew: true, Pip: true, Uv: true, VSCode: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := agentspec.Needs(tt.in); got != tt.want {
				t.Fatalf("prewarmNeeds = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestNodePackagesIncludesVersionSpec(t *testing.T) {
	selected := []agents.Agent{
		{Strategies: []agents.UpdateStrategy{{Kind: agents.KindNative}, {Kind: agents.KindNpm, Package: "pkg", Version: "beta"}}},
		{Strategies: []agents.UpdateStrategy{{Kind: agents.KindBun, Package: "pkg"}}},
		{Strategies: []agents.UpdateStrategy{{Kind: agents.KindYarn, Package: "pkg", Version: "beta"}}},
	}
	want := []detect.PackageQuery{
		{Package: "pkg", Spec: "beta"},
		{Package: "pkg"},
	}
	if got := nodePackages(selected); !reflect.DeepEqual(got, want) {
		t.Fatalf("nodePackages = %#v, want %#v", got, want)
	}
}

func TestNodePackagesIncludesSecondaryPackages(t *testing.T) {
	selected := []agents.Agent{defaultAgent(t, "opencode"), defaultAgent(t, "opencode2")}
	want := []detect.PackageQuery{
		{Package: "opencode-ai"},
		{Package: "@opencode/cli"},
		{Package: "@opencode-ai/cli", Spec: "beta"},
	}
	if got := nodePackages(selected); !reflect.DeepEqual(got, want) {
		t.Fatalf("nodePackages(opencode, opencode2) = %#v, want %#v", got, want)
	}
}

func TestExtensionIDsDeduplicatesCaseInsensitively(t *testing.T) {
	selected := []agents.Agent{
		{Strategies: []agents.UpdateStrategy{{Kind: agents.KindVSCode, ExtensionID: "RooVeterinaryInc.roo-cline"}, {Kind: agents.KindVSCode, ExtensionID: "rooveterinaryinc.roo-cline"}}},
	}
	got := extensionIDs(selected)
	if len(got) != 1 || got[0] != "RooVeterinaryInc.roo-cline" {
		t.Fatalf("extensionIDs = %#v, want single RooVeterinaryInc.roo-cline", got)
	}
}
