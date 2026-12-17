// Agent selection (--only/--skip) and the derived prefetch/prewarm sets.
package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/agentspec"
	"github.com/chhoumann/uca/internal/detect"
)

func noSelectionMessage(unknown []string, all []agents.Agent) string {
	if len(unknown) > 0 {
		return fmt.Sprintf("no agents selected (unknown: %s; valid: %s)", strings.Join(unknown, " "), knownAgentNames(all))
	}
	return "no agents selected"
}

func knownAgentNames(all []agents.Agent) string {
	names := make([]string, 0, len(all))
	for _, a := range all {
		names = append(names, a.Name)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

func filterAgents(all []agents.Agent, onlyRaw, skipRaw string) ([]agents.Agent, []string) {
	known := make(map[string]string, len(all))
	for _, agent := range all {
		name := strings.ToLower(agent.Name)
		known[name] = name
		for _, alias := range agent.Aliases {
			alias = strings.ToLower(strings.TrimSpace(alias))
			if alias == "" {
				continue
			}
			known[alias] = name
		}
	}

	only, onlyUnknown := normalizeAgentList(parseList(onlyRaw), known)
	skip, skipUnknown := normalizeAgentList(parseList(skipRaw), known)

	// Distinguish "no --only given" (select all) from "--only given but every
	// entry was unknown" (select none). Without this, a typo like `--only bogus`
	// would fall through to selecting every agent.
	onlyProvided := strings.TrimSpace(onlyRaw) != ""

	unknownSet := map[string]bool{}
	for _, name := range onlyUnknown {
		unknownSet[name] = true
	}
	for _, name := range skipUnknown {
		unknownSet[name] = true
	}

	selected := make([]agents.Agent, 0, len(all))
	for _, agent := range all {
		// only/skip are keyed by lowercased canonical names; match the same way
		// so a user-defined agent with an uppercase name is still targetable.
		name := strings.ToLower(agent.Name)
		if onlyProvided && !only[name] {
			continue
		}
		if skip[name] {
			continue
		}
		selected = append(selected, agent)
	}

	return selected, slices.Sorted(maps.Keys(unknownSet))
}

func normalizeAgentList(items map[string]bool, known map[string]string) (map[string]bool, []string) {
	normalized := map[string]bool{}
	unknown := []string{}
	for name := range items {
		canonical, ok := known[name]
		if !ok {
			unknown = append(unknown, name)
			continue
		}
		normalized[canonical] = true
	}
	return normalized, unknown
}

func parseList(raw string) map[string]bool {
	items := map[string]bool{}
	if strings.TrimSpace(raw) == "" {
		return items
	}
	for part := range strings.SplitSeq(raw, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" {
			continue
		}
		items[name] = true
	}
	return items
}

// nodePackages returns the distinct node package specs the selected agents
// reference, in selection order.
func nodePackages(selected []agents.Agent) []detect.PackageQuery {
	pkgs := []detect.PackageQuery{}
	seen := map[string]bool{}
	for _, agent := range selected {
		for _, strat := range agent.Strategies {
			pkg := strings.TrimSpace(strat.Package)
			if !agentspec.IsNodeKind(strat.Kind) || pkg == "" {
				continue
			}
			spec := strings.TrimSpace(strat.Version)
			keySpec := spec
			if keySpec == "" {
				keySpec = "latest"
			}
			key := pkg + "\x00" + keySpec
			if !seen[key] {
				seen[key] = true
				pkgs = append(pkgs, detect.PackageQuery{Package: pkg, Spec: spec})
			}
		}
	}
	return pkgs
}

// extensionIDs returns the distinct VS Code extension IDs the selected agents
// reference, in selection order.
func extensionIDs(selected []agents.Agent) []string {
	ids := []string{}
	seen := map[string]bool{}
	add := func(id string) {
		id = strings.TrimSpace(id)
		key := strings.ToLower(id)
		if key != "" && !seen[key] {
			seen[key] = true
			ids = append(ids, id)
		}
	}
	for _, agent := range selected {
		for _, strat := range agent.Strategies {
			if strat.Kind == agents.KindVSCode {
				add(strat.ExtensionID)
			}
		}
	}
	return ids
}
