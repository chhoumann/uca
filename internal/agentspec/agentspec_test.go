package agentspec

import (
	"reflect"
	"testing"

	"github.com/chhoumann/uca/internal/agents"
)

func TestNodeUpdateCommandPinnedVersion(t *testing.T) {
	got := nodeUpdateCommand(agents.UpdateStrategy{Kind: agents.KindNpm, Package: "pkg", Version: "1.2.3"})
	want := []string{"npm", "install", "-g", "pkg@1.2.3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pinned nodeUpdateCommand = %#v, want %#v", got, want)
	}
	got = nodeUpdateCommand(agents.UpdateStrategy{Kind: agents.KindBun, Package: "pkg"})
	if !reflect.DeepEqual(got, []string{"bun", "add", "-g", "pkg@latest"}) {
		t.Fatalf("unpinned nodeUpdateCommand = %#v", got)
	}
}

func TestNodeUpdateCommandUsesLatestTag(t *testing.T) {
	tests := []struct {
		name  string
		strat agents.UpdateStrategy
		want  []string
	}{
		{name: "npm", strat: agents.UpdateStrategy{Kind: agents.KindNpm, Package: "pkg"}, want: []string{"npm", "install", "-g", "pkg@latest"}},
		{name: "pnpm", strat: agents.UpdateStrategy{Kind: agents.KindPnpm, Package: "pkg"}, want: []string{"pnpm", "add", "-g", "pkg@latest"}},
		{name: "yarn", strat: agents.UpdateStrategy{Kind: agents.KindYarn, Package: "pkg"}, want: []string{"yarn", "global", "add", "pkg@latest"}},
		{name: "bun", strat: agents.UpdateStrategy{Kind: agents.KindBun, Package: "pkg"}, want: []string{"bun", "add", "-g", "pkg@latest"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := nodeUpdateCommand(tt.strat); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("nodeUpdateCommand() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestNodeBatchUpdateCommand(t *testing.T) {
	tests := []struct {
		name string
		kind agents.Kind
		pkgs []string
		want []string
	}{
		{name: "npm", kind: agents.KindNpm, pkgs: []string{"a", "b"}, want: []string{"npm", "install", "-g", "a@latest", "b@latest"}},
		{name: "pnpm", kind: agents.KindPnpm, pkgs: []string{"a", "b"}, want: []string{"pnpm", "add", "-g", "a@latest", "b@latest"}},
		{name: "yarn", kind: agents.KindYarn, pkgs: []string{"a", "b"}, want: []string{"yarn", "global", "add", "a@latest", "b@latest"}},
		{name: "bun", kind: agents.KindBun, pkgs: []string{"a", "b"}, want: []string{"bun", "add", "-g", "a@latest", "b@latest"}},
		{name: "npm_skips_empty", kind: agents.KindNpm, pkgs: []string{"a", "", "  ", "b"}, want: []string{"npm", "install", "-g", "a@latest", "b@latest"}},
		{name: "unknown", kind: "nope", pkgs: []string{"a", "b"}, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NodeBatchUpdateCommand(tt.kind, tt.pkgs); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("NodeBatchUpdateCommand() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestLockKey(t *testing.T) {
	if (Resolved{Method: agents.KindBrew}).LockKey() != agents.KindBrew || (Resolved{Method: agents.KindNative}).LockKey() != "" {
		t.Fatal("brew must use its own lock and native updates must run independently")
	}
}

func TestIsNodeKind(t *testing.T) {
	tests := []struct {
		kind agents.Kind
		want bool
	}{
		{agents.KindNpm, true},
		{agents.KindPnpm, true},
		{agents.KindYarn, true},
		{agents.KindBun, true},
		{agents.KindNative, false},
		{agents.KindBrew, false},
		{agents.KindPip, false},
		{agents.KindUv, false},
		{agents.KindVSCode, false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsNodeKind(tt.kind); got != tt.want {
			t.Errorf("IsNodeKind(%q) = %v, want %v", tt.kind, got, tt.want)
		}
	}
}

func TestDefaultStrategies(t *testing.T) {
	for _, a := range agents.Default() {
		for _, s := range a.Strategies {
			if err := Validate(a, s); err != nil {
				t.Errorf("%s (%s): %v", a.Name, s.Kind, err)
			}
		}
	}
}
