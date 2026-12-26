package agentspec

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/chhoumann/uca/internal/agents"
)

// fakeEnv is a configurable in-memory implementation of the Env interface, so
// Resolve can be unit-tested without touching PATH or running commands.
type fakeEnv struct {
	bins      map[string]bool
	nodeMgrs  map[agents.Kind]bool
	mgrForBin map[string]agents.Kind
	pkgForBin map[string]string
	mgrForPkg map[string]agents.Kind
	binInMgr  map[string]bool // key: kind+"|"+name
	brew      bool
	brewSet   map[string]bool
	python    bool
	pipSet    map[string]bool
	uv        bool
	uvSet     map[string]bool
	code      string
	vscodeSet map[string]bool
	help      map[string]bool // key: binary+"|"+contains
	err       error
	timedOut  map[string]bool // lookups that ran out of time, by manager or binary
}

func (f fakeEnv) late(lookup string) error {
	if f.timedOut[lookup] {
		return errors.New("`" + lookup + "` ran out of time")
	}
	return nil
}

func (f fakeEnv) NodePackageForBinary(n string) string { return f.pkgForBin[n] }
func (f fakeEnv) HasBinary(n string) bool              { return f.bins[n] }
func (f fakeEnv) HasNodeManager(k agents.Kind) bool    { return f.nodeMgrs[k] }
func (f fakeEnv) NodeManagerForBinary(n string) (agents.Kind, error) {
	return f.mgrForBin[n], f.late("node bin")
}
func (f fakeEnv) NodeBinHasBinary(k agents.Kind, n string) (bool, error) {
	return f.binInMgr[string(k)+"|"+n], f.late("node bin")
}
func (f fakeEnv) NodeManagerHasPackage(k agents.Kind, p string) (bool, error) {
	return f.mgrForPkg[p] == k, f.late(string(k) + " list")
}
func (f fakeEnv) NodeManagerForPackage(p string) (agents.Kind, error) {
	return f.mgrForPkg[p], f.late("node list")
}
func (f fakeEnv) HasBrew() bool                    { return f.brew }
func (f fakeEnv) BrewHas(x string) (bool, error)   { return f.brewSet[x], f.late("brew") }
func (f fakeEnv) HasPython() bool                  { return f.python }
func (f fakeEnv) PipHas(x string) (bool, error)    { return f.pipSet[x], f.late("pip") }
func (f fakeEnv) HasUv() bool                      { return f.uv }
func (f fakeEnv) UvHas(x string) (bool, error)     { return f.uvSet[x], f.late("uv") }
func (f fakeEnv) CodeCmd() string                  { return f.code }
func (f fakeEnv) VscodeHas(x string) (bool, error) { return f.vscodeSet[x], f.late("vscode") }
func (f fakeEnv) HelpMatches(b, c string) (bool, error) {
	if c == "" {
		return true, nil
	}
	return f.help[b+"|"+c], f.late(b)
}
func (f fakeEnv) Err() error { return f.err }

func agentByName(t *testing.T, name string) agents.Agent {
	t.Helper()
	for _, a := range agents.Default() {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("Default() missing %s", name)
	return agents.Agent{}
}

func TestResolveAntigravityUsesAgy(t *testing.T) {
	r := Resolve(agentByName(t, "antigravity"), fakeEnv{bins: map[string]bool{"agy": true}})
	if !reflect.DeepEqual(r.Cmd, []string{"agy", "update"}) {
		t.Fatalf("cmd = %#v", r.Cmd)
	}
	if !reflect.DeepEqual(r.VersionCmd, []string{"agy", "--version"}) {
		t.Fatalf("versionCmd = %#v", r.VersionCmd)
	}

	r = Resolve(agentByName(t, "antigravity"), fakeEnv{})
	if r.Cmd != nil || r.Reason != agents.ReasonMissing {
		t.Fatalf("absent agy: cmd = %#v, reason = %q, want nil/%q", r.Cmd, r.Reason, agents.ReasonMissing)
	}
}

func TestResolveCursorPrefersAgentWhenBothInstalled(t *testing.T) {
	env := fakeEnv{bins: map[string]bool{"agent": true, "cursor-agent": true}, help: map[string]bool{"agent|Cursor Agent": true}}
	r := Resolve(agentByName(t, "cursor"), env)
	if !reflect.DeepEqual(r.Cmd, []string{"agent", "update"}) {
		t.Fatalf("cmd = %#v", r.Cmd)
	}
	if !reflect.DeepEqual(r.VersionCmd, []string{"agent", "--version"}) {
		t.Fatalf("versionCmd = %#v", r.VersionCmd)
	}
	if !strings.Contains(r.Detail, "binary agent found") {
		t.Fatalf("detail = %q", r.Detail)
	}
}

func TestResolveCursorUsesAgentWhenOnlyAgentInstalled(t *testing.T) {
	env := fakeEnv{bins: map[string]bool{"agent": true}, help: map[string]bool{"agent|Cursor Agent": true}}
	r := Resolve(agentByName(t, "cursor"), env)
	if !reflect.DeepEqual(r.Cmd, []string{"agent", "update"}) {
		t.Fatalf("cmd = %#v", r.Cmd)
	}
}

func TestResolveCursorFallsBackToCursorAgent(t *testing.T) {
	env := fakeEnv{bins: map[string]bool{"cursor-agent": true}}
	r := Resolve(agentByName(t, "cursor"), env)
	if !reflect.DeepEqual(r.Cmd, []string{"cursor-agent", "update"}) {
		t.Fatalf("cmd = %#v", r.Cmd)
	}
	if !reflect.DeepEqual(r.VersionCmd, []string{"cursor-agent", "--version"}) {
		t.Fatalf("versionCmd = %#v", r.VersionCmd)
	}
}

func TestResolveCursorFallsBackWhenAgentIdentityFails(t *testing.T) {
	// agent present but --help doesn't identify Cursor; cursor-agent present.
	env := fakeEnv{bins: map[string]bool{"agent": true, "cursor-agent": true}}
	r := Resolve(agentByName(t, "cursor"), env)
	if !reflect.DeepEqual(r.Cmd, []string{"cursor-agent", "update"}) {
		t.Fatalf("cmd = %#v", r.Cmd)
	}
	if r.Reason != "" {
		t.Fatalf("reason = %q, want empty", r.Reason)
	}
}

func TestResolveCursorRejectsUnrelatedAgent(t *testing.T) {
	env := fakeEnv{bins: map[string]bool{"agent": true}}
	r := Resolve(agentByName(t, "cursor"), env)
	if r.Cmd != nil {
		t.Fatalf("cmd = %#v, want nil", r.Cmd)
	}
	if r.Reason != agents.ReasonMissing {
		t.Fatalf("reason = %q, want %q", r.Reason, agents.ReasonMissing)
	}
	if !strings.Contains(r.Detail, "did not identify Cursor Agent") {
		t.Fatalf("detail = %q", r.Detail)
	}
}

func TestResolveNativeDefaultsToAgentFields(t *testing.T) {
	env := fakeEnv{bins: map[string]bool{"amp": true}}
	r := Resolve(agentByName(t, "amp"), env)
	if !reflect.DeepEqual(r.Cmd, []string{"amp", "update"}) {
		t.Fatalf("cmd = %#v", r.Cmd)
	}
	if !reflect.DeepEqual(r.VersionCmd, []string{"amp", "--version"}) {
		t.Fatalf("versionCmd = %#v", r.VersionCmd)
	}
	if !strings.Contains(r.Detail, "binary amp found") {
		t.Fatalf("detail = %q, want selected amp binary", r.Detail)
	}
}

func TestResolveBrew(t *testing.T) {
	env := fakeEnv{brew: true, brewSet: map[string]bool{"copilot-cli": true}}
	r := Resolve(agentByName(t, "copilot"), env)
	if !reflect.DeepEqual(r.Cmd, []string{"brew", "upgrade", "copilot-cli"}) || r.Method != agents.KindBrew {
		t.Fatalf("brew resolve = %#v method %q", r.Cmd, r.Method)
	}
}

// omp's own updater is installer-aware (for a brew-owned binary it runs
// `brew update` before `brew upgrade`), so it must win over the brew/bun
// strategies whenever the binary exists: a plain `brew upgrade` only refreshes
// taps per Homebrew's periodic auto-update policy, while `omp update` sees a
// just-published release immediately.
func TestResolveOmpPrefersNativeOverBrew(t *testing.T) {
	env := fakeEnv{
		bins:    map[string]bool{"omp": true},
		brew:    true,
		brewSet: map[string]bool{"omp": true},
	}
	r := Resolve(agentByName(t, "omp"), env)
	if !reflect.DeepEqual(r.Cmd, []string{"omp", "update"}) || r.Method != agents.KindNative {
		t.Fatalf("omp resolve = %#v method %q, want native omp update", r.Cmd, r.Method)
	}
}

func TestResolveOmpFallsBackToBrewWithoutBinary(t *testing.T) {
	env := fakeEnv{brew: true, brewSet: map[string]bool{"omp": true}}
	r := Resolve(agentByName(t, "omp"), env)
	if !reflect.DeepEqual(r.Cmd, []string{"brew", "upgrade", "omp"}) || r.Method != agents.KindBrew {
		t.Fatalf("omp resolve = %#v method %q, want brew fallback", r.Cmd, r.Method)
	}
}

func TestResolvePip(t *testing.T) {
	env := fakeEnv{python: true, pipSet: map[string]bool{"aider-chat": true}}
	r := Resolve(agentByName(t, "aider"), env)
	want := []string{"python3", "-m", "pip", "install", "-U", "--upgrade-strategy", "only-if-needed", "aider-chat"}
	if !reflect.DeepEqual(r.Cmd, want) || r.Method != agents.KindPip {
		t.Fatalf("pip resolve = %#v method %q", r.Cmd, r.Method)
	}
}

func TestResolveUv(t *testing.T) {
	env := fakeEnv{uv: true, uvSet: map[string]bool{"aider-chat": true}}
	r := Resolve(agentByName(t, "aider"), env)
	want := []string{"uv", "tool", "install", "--force", "--python", "python3.12", "--with", "pip", "aider-chat@latest"}
	if !reflect.DeepEqual(r.Cmd, want) || r.Method != agents.KindUv {
		t.Fatalf("uv resolve = %#v method %q", r.Cmd, r.Method)
	}
}

func TestResolveVSCode(t *testing.T) {
	env := fakeEnv{code: "code", vscodeSet: map[string]bool{"RooVeterinaryInc.roo-cline": true}}
	r := Resolve(agentByName(t, "roocode"), env)
	want := []string{"code", "--install-extension", "RooVeterinaryInc.roo-cline", "--force"}
	if !reflect.DeepEqual(r.Cmd, want) || r.Method != agents.KindVSCode {
		t.Fatalf("vscode resolve = %#v method %q", r.Cmd, r.Method)
	}
}

func TestResolveVSCodeMissingCode(t *testing.T) {
	env := fakeEnv{code: ""}
	r := Resolve(agentByName(t, "roocode"), env)
	if r.Cmd != nil || r.Reason != agents.ReasonMissingCode {
		t.Fatalf("missing-code resolve = %#v reason %q", r.Cmd, r.Reason)
	}
}

func TestResolveManualInstall(t *testing.T) {
	// binary present but no supported install method -> manual.
	env := fakeEnv{bins: map[string]bool{"gemini": true}}
	r := Resolve(agentByName(t, "gemini"), env)
	if r.Cmd != nil || r.Reason != agents.ReasonManualInstall {
		t.Fatalf("manual resolve = %#v reason %q", r.Cmd, r.Reason)
	}
}

func TestResolveNodeByPackageList(t *testing.T) {
	// installed via a node manager's global package list (not bin dir).
	env := fakeEnv{
		nodeMgrs:  map[agents.Kind]bool{agents.KindNpm: true, agents.KindPnpm: true, agents.KindYarn: true, agents.KindBun: true},
		mgrForPkg: map[string]agents.Kind{"@openai/codex": agents.KindNpm},
		bins:      map[string]bool{"codex": true},
	}
	r := Resolve(agentByName(t, "codex"), env)
	if !reflect.DeepEqual(r.Cmd, []string{"npm", "install", "-g", "@openai/codex@latest"}) || r.Method != agents.KindNpm {
		t.Fatalf("node resolve = %#v method %q", r.Cmd, r.Method)
	}
	if r.Pkg != "@openai/codex" {
		t.Fatalf("pkg = %q", r.Pkg)
	}
}

func TestResolveNodeBinDirFallbackKeepsPin(t *testing.T) {
	// Binary PATH-resolves outside every manager bin dir (e.g. a shim), package
	// list lookup misses, so resolution falls back to bin-dir containment. The
	// pinned version must survive that path, or the agent is silently batched
	// to @latest by the orchestrator.
	agent := agents.Agent{
		Name:       "one",
		Binary:     "one",
		VersionCmd: []string{"one", "--version"},
		Strategies: []agents.UpdateStrategy{{Kind: agents.KindNpm, Package: "pkg-one", Version: "1.2.3"}},
	}
	env := fakeEnv{
		nodeMgrs: map[agents.Kind]bool{agents.KindNpm: true},
		bins:     map[string]bool{"one": true},
		binInMgr: map[string]bool{"npm|one": true},
	}
	r := Resolve(agent, env)
	if r.Version != "1.2.3" {
		t.Fatalf("version = %q, want %q (pin must survive the bin-dir fallback)", r.Version, "1.2.3")
	}
	if !reflect.DeepEqual(r.Cmd, []string{"npm", "install", "-g", "pkg-one@1.2.3"}) || r.Method != agents.KindNpm || r.Pkg != "pkg-one" {
		t.Fatalf("resolve = %#v", r)
	}
}

func TestResolveOpenCodePreservesPackageOwner(t *testing.T) {
	for _, tt := range []struct{ name, owner, pkg, spec string }{
		{"opencode", "opencode-ai", "opencode-ai", ""},
		{"opencode", "@opencode/cli", "@opencode/cli", ""},
		{"opencode2", "@opencode/cli", "@opencode/cli", ""},
		{"opencode2", "@opencode-ai/cli", "@opencode-ai/cli", "beta"},
		{"opencode", "unrelated", "", ""},
	} {
		t.Run(tt.name+"/"+tt.owner, func(t *testing.T) {
			env := fakeEnv{
				bins:      map[string]bool{tt.name: true},
				nodeMgrs:  map[agents.Kind]bool{agents.KindBun: true},
				mgrForBin: map[string]agents.Kind{tt.name: agents.KindBun},
				pkgForBin: map[string]string{tt.name: tt.owner},
			}
			got := Resolve(agentByName(t, tt.name), env)
			if got.Pkg != tt.pkg || got.Version != tt.spec {
				t.Fatalf("resolved = %#v", got)
			}
			if tt.pkg == "" && got.Cmd != nil {
				t.Fatalf("unrecognized owner gets update: %#v", got)
			}
		})
	}
}

func TestResolveOpenCodeFindsAlternativePackageWithoutBinary(t *testing.T) {
	env := fakeEnv{nodeMgrs: map[agents.Kind]bool{agents.KindNpm: true}, mgrForPkg: map[string]agents.Kind{"@opencode/cli": agents.KindNpm}}
	got := Resolve(agentByName(t, "opencode"), env)
	if got.Pkg != "@opencode/cli" {
		t.Fatalf("resolved = %#v", got)
	}
}

func TestResolveCanceledEnvSurfacesCanceledNotMissing(t *testing.T) {
	r := Resolve(agentByName(t, "amp"), fakeEnv{err: context.Canceled})
	if r.Cmd != nil || r.Reason != agents.ReasonCanceled {
		t.Fatalf("Resolve on canceled env = %#v, want Reason=%q", r, agents.ReasonCanceled)
	}
}

// A lookup that ran out of time is unknown, not "not installed there": trying
// the next strategy instead could install a second copy.
func TestResolveDoesNotGuessAfterTimeout(t *testing.T) {
	npmPnpm := map[agents.Kind]bool{agents.KindNpm: true, agents.KindPnpm: true}
	for _, tc := range []struct {
		name, agent, late string
		env               fakeEnv
		want              []string // nil: skipped with the reason timeout
	}{
		{"brew before npm", "copilot", "brew", fakeEnv{brew: true, nodeMgrs: npmPnpm, mgrForBin: map[string]agents.Kind{"copilot": agents.KindNpm}}, nil},
		{"npm list before native", "droid", "node list", fakeEnv{nodeMgrs: npmPnpm}, nil},
		{"npm list before pnpm", "codex", "node list", fakeEnv{nodeMgrs: npmPnpm, binInMgr: map[string]bool{"pnpm|codex": true}}, nil},
		{"uv before pip", "aider", "uv", fakeEnv{uv: true, python: true, pipSet: map[string]bool{"aider-chat": true}}, nil},
		{"pip", "aider", "pip", fakeEnv{python: true}, nil},
		{"vscode", "roocode", "vscode", fakeEnv{code: "code"}, nil},
		{"agent --help before cursor-agent", "cursor", "agent", fakeEnv{bins: map[string]bool{"agent": true, "cursor-agent": true}}, nil},
		{"bin dirs", "codex", "node bin", fakeEnv{nodeMgrs: npmPnpm}, nil},
		{"npm bin dir, not listed", "codex", "node bin", fakeEnv{nodeMgrs: npmPnpm, mgrForBin: map[string]agents.Kind{"codex": agents.KindNpm}}, nil},
		{"pnpm bin dir and list, npm unknown", "codex", "node bin, npm list", fakeEnv{nodeMgrs: npmPnpm, mgrForBin: map[string]agents.Kind{"codex": agents.KindPnpm}, mgrForPkg: map[string]agents.Kind{"@openai/codex": agents.KindPnpm}}, nil},
		{"pnpm bin dir and list, not in npm", "codex", "node bin", fakeEnv{nodeMgrs: npmPnpm, mgrForBin: map[string]agents.Kind{"codex": agents.KindPnpm}, mgrForPkg: map[string]agents.Kind{"@openai/codex": agents.KindPnpm}}, []string{"pnpm", "add", "-g", "@openai/codex@latest"}},
		{"npm bin dir and list, pnpm unknown", "codex", "node bin, pnpm list", fakeEnv{nodeMgrs: npmPnpm, mgrForBin: map[string]agents.Kind{"codex": agents.KindNpm}, mgrForPkg: map[string]agents.Kind{"@openai/codex": agents.KindNpm}}, []string{"npm", "install", "-g", "@openai/codex@latest"}},
		{"earlier strategy already matched", "aider", "pip", fakeEnv{uv: true, uvSet: map[string]bool{"aider-chat": true}, python: true}, []string{"uv", "tool", "install", "--force", "--python", "python3.12", "--with", "pip", "aider-chat@latest"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := tc.env
			if env.bins == nil {
				env.bins = map[string]bool{tc.agent: true}
			}
			env.timedOut = map[string]bool{}
			for late := range strings.SplitSeq(tc.late, ", ") {
				env.timedOut[late] = true
			}
			r := Resolve(agentByName(t, tc.agent), env)
			if !reflect.DeepEqual(r.Cmd, tc.want) {
				t.Fatalf("cmd = %q, want %q", r.Cmd, tc.want)
			}
			if tc.want == nil && (r.Reason != agents.ReasonTimeout || !strings.Contains(r.Detail, "ran out of time")) {
				t.Fatalf("reason %q, detail %q, want a timeout", r.Reason, r.Detail)
			}
		})
	}
}
