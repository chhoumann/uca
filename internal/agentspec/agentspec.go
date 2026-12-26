// Package agentspec resolves how to update an agent. Resolve walks an agent's
// strategies in order, probing the environment through the Env interface
// (satisfied structurally by *detect.Env), and returns the first applicable
// update command. The command builders alongside it are pure functions over
// the agent registry types.
package agentspec

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/chhoumann/uca/internal/agents"
)

// versionSpec returns the version selector for a package spec: a tag or exact
// version when set, otherwise "latest" (forced to avoid getting stuck on old
// minor/prerelease versions, common for 0.x CLIs).
func versionSpec(v string) string {
	if s := strings.TrimSpace(v); s != "" {
		return s
	}
	return "latest"
}

func nodeUpdateCommand(strat agents.UpdateStrategy) []string {
	if len(strat.Command) > 0 {
		return strat.Command
	}
	prefix := kinds[strat.Kind].nodePrefix
	if prefix == nil {
		return nil
	}
	cmd := make([]string, 0, len(prefix)+1)
	cmd = append(cmd, prefix...)
	return append(cmd, strat.Package+"@"+versionSpec(strat.Version))
}

// NodeBatchUpdateCommand builds one install command that updates several @latest
// packages at once under a single manager.
func NodeBatchUpdateCommand(kind agents.Kind, pkgs []string) []string {
	prefix := kinds[kind].nodePrefix
	if prefix == nil {
		return nil
	}
	args := make([]string, 0, len(prefix)+len(pkgs))
	args = append(args, prefix...)
	for _, pkg := range pkgs {
		if strings.TrimSpace(pkg) == "" {
			continue
		}
		args = append(args, pkg+"@latest")
	}
	return args
}

// Env is the minimal environment-capability surface Resolve needs. *detect.Env
// satisfies it structurally, so cmd passes the concrete type without an adapter.
// Errors mean that a lookup ran out of time, so the answer is unknown.
type Env interface {
	HasBinary(name string) bool
	HasNodeManager(kind agents.Kind) bool
	NodeManagerForBinary(name string) (agents.Kind, error)
	NodePackageForBinary(name string) string
	NodeBinHasBinary(kind agents.Kind, name string) (bool, error)
	NodeManagerForPackage(pkg string) (agents.Kind, error)
	NodeManagerHasPackage(kind agents.Kind, pkg string) (bool, error)
	HasBrew() bool
	BrewHas(formula string) (bool, error)
	HasPython() bool
	PipHas(pkg string) (bool, error)
	HasUv() bool
	UvHas(pkg string) (bool, error)
	CodeCmd() string
	VscodeHas(extID string) (bool, error)
	HelpMatches(binary, contains string) (bool, error)
	Err() error
}

// Resolved is the outcome of resolving an agent against the environment: the
// update command and how it was chosen.
type Resolved struct {
	Cmd        []string
	Reason     string
	Method     agents.Kind
	Batchable  bool
	Detail     string
	VersionCmd []string
	// Pkg is the package/formula identifier the update targets, used by --check to
	// look up the latest version. Empty when latest is not knowable.
	Pkg string
	// Version is the version spec for a resolved node strategy (empty means
	// @latest). Only node kinds populate it; a uv spec is baked directly into Cmd.
	Version string
}

func nativeBinary(agent agents.Agent, strat agents.UpdateStrategy) string {
	if strat.Binary != "" {
		return strat.Binary
	}
	return agent.Binary
}

func nativeVersionCmd(agent agents.Agent, strat agents.UpdateStrategy) []string {
	if len(strat.VersionCmd) > 0 {
		return strat.VersionCmd
	}
	return agent.VersionCmd
}

type resolver struct {
	agent              agents.Agent
	env                Env
	codeMissing        bool
	nativeIdentityMiss string
	managersResolved   bool
	nodeManager        agents.Kind
	nodeManagerErr     error
	packageOwner       string
}

// unknown stops resolution. The strategy may be the one that owns the agent, so
// falling through to the next could install a second copy.
func unknown(err error) Resolved {
	return Resolved{Reason: agents.ReasonTimeout, Detail: strings.ReplaceAll(err.Error(), "\n", ", ") + ", so uca cannot tell how to update it"}
}

// Resolve tries strategies in order. Only unpinned, generated node commands
// can be replaced by a single @latest install.
func Resolve(agent agents.Agent, env Env) Resolved {
	if errors.Is(env.Err(), context.Canceled) {
		return Resolved{Reason: agents.ReasonCanceled, Detail: "detection canceled"}
	}
	r := resolver{agent: agent, env: env}
	for _, s := range agent.Strategies {
		spec, ok := kinds[s.Kind]
		if !ok {
			continue
		}
		res := spec.resolve(&r, s)
		if res.Cmd == nil && res.Pkg == "" {
			if errors.Is(env.Err(), context.Canceled) {
				return Resolved{Reason: agents.ReasonCanceled, Detail: "detection canceled"}
			}
			if res.Reason != "" {
				return res
			}
			continue
		}
		res.Method = s.Kind
		if spec.nodePrefix != nil {
			res.Cmd = nodeUpdateCommand(s)
			res.Batchable = len(s.Command) == 0 && strings.TrimSpace(s.Version) == ""
		}
		return res
	}
	if errors.Is(env.Err(), context.Canceled) {
		return Resolved{Reason: agents.ReasonCanceled, Detail: "detection canceled"}
	}
	if r.codeMissing {
		return Resolved{Reason: agents.ReasonMissingCode, Detail: "VS Code CLI not found (code/codium/code-insiders)"}
	}
	if agent.Binary != "" && env.HasBinary(agent.Binary) {
		return Resolved{Reason: agents.ReasonManualInstall, Detail: "binary found but no supported install method detected"}
	}
	if r.nativeIdentityMiss != "" {
		return Resolved{Reason: agents.ReasonMissing, Detail: r.nativeIdentityMiss + "; no supported binary or install method detected"}
	}
	return Resolved{Reason: agents.ReasonMissing, Detail: "no supported binary or install method detected"}
}

func (r *resolver) native(s agents.UpdateStrategy) Resolved {
	binary := nativeBinary(r.agent, s)
	if binary != "" && !r.env.HasBinary(binary) {
		return Resolved{}
	}
	matches, err := r.env.HelpMatches(binary, s.HelpContains)
	if err != nil {
		return unknown(err)
	}
	if !matches {
		r.nativeIdentityMiss = fmt.Sprintf("binary %s found but help text did not identify %s", binary, s.HelpContains)
		return Resolved{}
	}
	return Resolved{Cmd: s.Command, Detail: fmt.Sprintf("binary %s found; using built-in update", binary), VersionCmd: nativeVersionCmd(r.agent, s)}
}

func (r *resolver) vscode(s agents.UpdateStrategy) Resolved {
	code := r.env.CodeCmd()
	if code == "" {
		r.codeMissing = true
		return Resolved{}
	}
	if has, err := r.env.VscodeHas(s.ExtensionID); err != nil {
		return unknown(err)
	} else if !has {
		return Resolved{}
	}
	return Resolved{Cmd: []string{code, "--install-extension", s.ExtensionID, "--force"}, Detail: fmt.Sprintf("VS Code extension %s installed (via %s)", s.ExtensionID, code), Pkg: s.ExtensionID}
}

// nodeManagerCertain reports whether the matched manager is the right one even
// though the bin dir of another is unknown. If that one turned out to be the same
// dir, the package lists would decide, and then the order of the strategies. So
// the matched manager must list the package, and none before it may.
func (r *resolver) nodeManagerCertain(pkg string) bool {
	for _, s := range r.agent.Strategies {
		has, err := r.env.NodeManagerHasPackage(s.Kind, pkg)
		if s.Kind == r.nodeManager {
			return has
		}
		if has || err != nil {
			return false
		}
	}
	return false
}

func (r *resolver) node(s agents.UpdateStrategy) Resolved {
	binary := r.agent.Binary
	if binary == "" || s.Package == "" || !r.env.HasNodeManager(s.Kind) {
		return Resolved{}
	}
	// Avoid probing managers at all when an earlier native strategy wins.
	if !r.managersResolved {
		r.managersResolved = true
		r.nodeManager, r.nodeManagerErr = r.env.NodeManagerForBinary(binary)
		r.packageOwner = r.env.NodePackageForBinary(binary)
	}
	if r.packageOwner != "" && r.packageOwner != s.Package {
		return Resolved{}
	}
	if r.nodeManagerErr != nil && !r.nodeManagerCertain(s.Package) {
		return unknown(r.nodeManagerErr)
	}
	detail := fmt.Sprintf("%s global bin has %s; updating package %s via %s", s.Kind, binary, s.Package, s.Kind)
	if r.nodeManager != "" {
		if r.nodeManager != s.Kind {
			return Resolved{}
		}
	} else if manager, err := r.env.NodeManagerForPackage(s.Package); err != nil {
		return unknown(err)
	} else if manager != "" {
		if manager != s.Kind {
			return Resolved{}
		}
		detail = fmt.Sprintf("%s global package %s installed; matched by package list; updating via %s", s.Kind, s.Package, s.Kind)
	} else if has, err := r.env.NodeBinHasBinary(s.Kind, binary); err != nil {
		return unknown(err)
	} else if !has {
		return Resolved{}
	}
	return Resolved{Pkg: s.Package, Version: s.Version, Detail: detail}
}
