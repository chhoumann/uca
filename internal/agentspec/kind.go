package agentspec

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/chhoumann/uca/internal/agents"
)

// VersionEnv supplies read-only metadata independently of resolution.
type VersionEnv interface {
	NodeInstalledVersion(agents.Kind, string) string
	NodeLatestVersion(context.Context, agents.Kind, string, string) string
	BrewLatest(context.Context, string) string
	VscodeVersion(string) string
	VSCodeMarketplaceLatest(context.Context, string) string
}

type PrewarmNeeds struct {
	Node, Brew, Pip, Uv, VSCode bool
}

type kindSpec struct {
	validate   func(agents.Agent, agents.UpdateStrategy) error
	resolve    func(*resolver, agents.UpdateStrategy) Resolved
	lock       agents.Kind
	prewarm    func(*PrewarmNeeds)
	nodePrefix []string
	installed  func(VersionEnv, Resolved) string
	latest     func(context.Context, VersionEnv, Resolved) string
}

var kinds = map[agents.Kind]kindSpec{
	agents.KindNative: {
		validate: func(_ agents.Agent, s agents.UpdateStrategy) error {
			if len(s.Command) == 0 || strings.TrimSpace(s.Command[0]) == "" {
				return errors.New(`missing "command"`)
			}
			return nil
		},
		resolve: (*resolver).native,
	},
	agents.KindNpm:  node(agents.KindNpm, "install", "-g"),
	agents.KindPnpm: node(agents.KindPnpm, "add", "-g"),
	agents.KindYarn: node(agents.KindYarn, "global", "add"),
	agents.KindBun:  node(agents.KindBun, "add", "-g"),
	agents.KindBrew: {
		validate: requirePackage,
		lock:     agents.KindBrew,
		prewarm:  func(n *PrewarmNeeds) { n.Brew = true },
		resolve: func(r *resolver, s agents.UpdateStrategy) Resolved {
			if !r.env.HasBrew() {
				return Resolved{}
			}
			if has, err := r.env.BrewHas(s.Package); err != nil {
				return unknown(err)
			} else if !has {
				return Resolved{}
			}
			return Resolved{Cmd: []string{"brew", "upgrade", s.Package}, Detail: fmt.Sprintf("brew formula %s installed", s.Package), Pkg: s.Package}
		},
		// A local tap can be stale until brew upgrade refreshes it. Use this
		// only for --check, never as evidence to skip an upgrade.
		latest: func(ctx context.Context, e VersionEnv, r Resolved) string { return e.BrewLatest(ctx, r.Pkg) },
	},
	agents.KindPip: {
		validate: requirePackage,
		lock:     agents.KindPip,
		prewarm:  func(n *PrewarmNeeds) { n.Pip = true },
		resolve: func(r *resolver, s agents.UpdateStrategy) Resolved {
			if !r.env.HasPython() {
				return Resolved{}
			}
			if has, err := r.env.PipHas(s.Package); err != nil {
				return unknown(err)
			} else if !has {
				return Resolved{}
			}
			return Resolved{Cmd: []string{"python3", "-m", "pip", "install", "-U", "--upgrade-strategy", "only-if-needed", s.Package}, Detail: fmt.Sprintf("pip package %s installed", s.Package), Pkg: s.Package}
		},
	},
	agents.KindUv: {
		validate: requirePackage,
		lock:     agents.KindUv,
		prewarm:  func(n *PrewarmNeeds) { n.Uv = true },
		resolve: func(r *resolver, s agents.UpdateStrategy) Resolved {
			if !r.env.HasUv() {
				return Resolved{}
			}
			if has, err := r.env.UvHas(s.Package); err != nil {
				return unknown(err)
			} else if !has {
				return Resolved{}
			}
			return Resolved{Cmd: []string{"uv", "tool", "install", "--force", "--python", "python3.12", "--with", "pip", s.Package + "@" + versionSpec(s.Version)}, Detail: fmt.Sprintf("uv tool %s installed", s.Package), Pkg: s.Package}
		},
	},
	agents.KindVSCode: {
		validate: func(_ agents.Agent, s agents.UpdateStrategy) error {
			if strings.TrimSpace(s.ExtensionID) == "" {
				return errors.New(`missing "extensionId"`)
			}
			return nil
		},
		lock:      agents.KindVSCode,
		prewarm:   func(n *PrewarmNeeds) { n.VSCode = true },
		resolve:   (*resolver).vscode,
		installed: func(e VersionEnv, r Resolved) string { return e.VscodeVersion(r.Pkg) },
		latest: func(ctx context.Context, e VersionEnv, r Resolved) string {
			return e.VSCodeMarketplaceLatest(ctx, r.Pkg)
		},
	},
}

func requirePackage(_ agents.Agent, s agents.UpdateStrategy) error {
	if strings.TrimSpace(s.Package) == "" {
		return errors.New(`missing "package"`)
	}
	return nil
}

func node(kind agents.Kind, args ...string) kindSpec {
	return kindSpec{
		validate: func(a agents.Agent, s agents.UpdateStrategy) error {
			if err := requirePackage(a, s); err != nil {
				return err
			}
			if strings.TrimSpace(a.Binary) == "" {
				return errors.New(`node strategies require the agent "binary" for bin-dir matching`)
			}
			if len(s.Command) > 0 && strings.TrimSpace(s.Command[0]) == "" {
				return errors.New(`empty executable in "command"`)
			}
			return nil
		},
		resolve:    (*resolver).node,
		lock:       kind,
		prewarm:    func(n *PrewarmNeeds) { n.Node = true },
		nodePrefix: append([]string{string(kind)}, args...),
		installed:  func(e VersionEnv, r Resolved) string { return e.NodeInstalledVersion(kind, r.Pkg) },
		latest: func(ctx context.Context, e VersionEnv, r Resolved) string {
			return e.NodeLatestVersion(ctx, kind, r.Pkg, r.Version)
		},
	}
}

func Validate(a agents.Agent, s agents.UpdateStrategy) error {
	spec, ok := kinds[s.Kind]
	if !ok {
		return fmt.Errorf("unknown kind %q", s.Kind)
	}
	return spec.validate(a, s)
}

func Needs(selected []agents.Agent) PrewarmNeeds {
	var needs PrewarmNeeds
	for _, a := range selected {
		for _, s := range a.Strategies {
			if warm := kinds[s.Kind].prewarm; warm != nil {
				warm(&needs)
			}
		}
	}
	return needs
}

func IsNodeKind(k agents.Kind) bool { return kinds[k].nodePrefix != nil }

func (r Resolved) LockKey() agents.Kind { return kinds[r.Method].lock }

func (r Resolved) Installed(env VersionEnv) string {
	if read := kinds[r.Method].installed; read != nil {
		return read(env, r)
	}
	return ""
}

func (r Resolved) Latest(ctx context.Context, env VersionEnv) string {
	if read := kinds[r.Method].latest; read != nil {
		return read(ctx, env, r)
	}
	return ""
}
