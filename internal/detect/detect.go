// Package detect probes the environment to decide how each agent is installed:
// which package managers are present, what their global bin dirs and package
// lists contain, installed VS Code extensions, and the latest available versions.
// Results are cached behind per-Env lazy loaders and are safe for concurrent use.
package detect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/agentspec"
	"github.com/chhoumann/uca/internal/runner"
	"github.com/chhoumann/uca/internal/version"
)

// nodeManager is one global node package manager's per-Env state.
type nodeManager struct {
	binDir func() (string, error)
	pkgs   func() (map[string]bool, error)
}

// nodeManagerDefs drives every per-kind dispatch for the global node package
// managers - install probe, global bin dir, global package list, and the
// latest-version CLI query - in resolution order. Adding a manager is one row
// here instead of a switch per operation. The probed binary is the kind itself.
var nodeManagerDefs = []struct {
	kind        agents.Kind
	binDir      func(*Env) (string, error)
	packages    func(*Env) (map[string]bool, error)
	modulesDir  func(*Env) string
	latestArgs  func(pkg, spec string) []string
	parseLatest func(out string) string
}{
	{
		kind:     agents.KindNpm,
		binDir:   (*Env).loadNpmBin,
		packages: (*Env).loadNpmPkgs,
		modulesDir: func(e *Env) string {
			if prefix, _ := e.npmPrefix(); prefix != "" {
				return globalNodeModulesDir(prefix)
			}
			return ""
		},
		latestArgs: func(pkg, spec string) []string {
			return []string{"npm", "view", pkg + "@" + versionSpec(spec), "version"}
		},
		parseLatest: version.ParseLatest,
	},
	{
		kind:     agents.KindPnpm,
		binDir:   cmdBinDir("pnpm", "bin", "-g"),
		packages: (*Env).loadPnpmPkgs,
		latestArgs: func(pkg, spec string) []string {
			return []string{"pnpm", "view", pkg + "@" + versionSpec(spec), "version", "--silent"}
		},
		parseLatest: version.ParseLatest,
	},
	{
		kind:     agents.KindYarn,
		binDir:   cmdBinDir("yarn", "global", "bin"),
		packages: cmdPackageList("yarn", "global", "list", "--depth=0"),
		latestArgs: func(pkg, spec string) []string {
			return []string{"yarn", "info", pkg + "@" + versionSpec(spec), "version", "--silent"}
		},
		parseLatest: version.ParseLatest,
	},
	{
		kind:     agents.KindBun,
		binDir:   (*Env).loadBunBin,
		packages: (*Env).loadBunPkgs,
		modulesDir: func(e *Env) string {
			dir, _ := e.nodeBinDir(agents.KindBun)
			return bunGlobalNodeModulesDir(dir)
		},
		// `bun info` needs `-g` to work outside of a JS project.
		latestArgs: func(pkg, spec string) []string {
			return []string{"bun", "info", "-g", pkg + "@" + versionSpec(spec), "version", "--json"}
		},
		// bun emits JSON: a scalar ("6.0.3") or the full manifest object. Parse
		// the top-level version explicitly so a dependency's version isn't
		// mistaken for it.
		parseLatest: func(out string) string {
			if v := version.ParseBunJSON(out); v != "" {
				return v
			}
			return version.ParseLatest(out)
		},
	},
}

// cmdBinDir builds a bin-dir loader that runs one command and returns the last
// non-empty trimmed line (so leading notice banners don't break path matching).
func cmdBinDir(args ...string) func(*Env) (string, error) {
	return func(e *Env) (string, error) {
		out, exitCode, err := e.probe(args...)
		if exitCode != 0 {
			return "", err
		}
		return lastNonEmptyLine(out), nil
	}
}

func lastNonEmptyLine(out string) string {
	last := ""
	for line := range strings.Lines(out) {
		if s := strings.TrimSpace(line); s != "" {
			last = s
		}
	}
	return last
}

// cmdPackageList builds a package-list loader that runs one command and parses
// "<name>@<version>" tokens from its output.
func cmdPackageList(args ...string) func(*Env) (map[string]bool, error) {
	return func(e *Env) (map[string]bool, error) {
		out, exitCode, err := e.probe(args...)
		if exitCode != 0 {
			return nil, err
		}
		return parsePackageListOutput(out), nil
	}
}

// Env holds detected environment state. Construct it with New; its methods are
// safe for concurrent use.
type Env struct {
	// Timeout limits each probe on its own (0 means no limit), so a stuck one
	// does not use up the time of the next. Set it before the first lookup.
	Timeout time.Duration

	ctx context.Context

	hasBrew   bool
	hasUv     bool
	hasPython bool
	codeCmd   string

	node map[agents.Kind]*nodeManager // keyed by kind, see nodeManagerDefs

	npmPrefix    func() (string, error)
	uvTools      func() (map[string]bool, error)
	brewFormulae func() (map[string]bool, error)
	pipPkgs      func() (map[string]bool, error)

	codeExtsMu     sync.Mutex
	codeExtsLoaded bool
	codeExts       map[string]string
	codeExtsErr    error

	npmRegistry npmRegistryConfig

	mu           sync.Mutex
	binPathCache map[string]string
	helpChecks   map[string]bool
	latestCache  map[string]string
	latestFlight map[string]*latestFlight
}

// New probes which managers/tools are installed and returns a ready Env.
func New(ctx context.Context) *Env {
	e := &Env{
		ctx:          ctx,
		hasBrew:      hasBinary("brew"),
		hasUv:        hasBinary("uv"),
		hasPython:    hasBinary("python3"),
		codeCmd:      detectCodeCmd(),
		node:         make(map[agents.Kind]*nodeManager, len(nodeManagerDefs)),
		binPathCache: map[string]string{},
		helpChecks:   map[string]bool{},
		latestCache:  map[string]string{},
		latestFlight: map[string]*latestFlight{},
	}
	e.npmPrefix = sync.OnceValues(e.loadNpmPrefix)
	e.uvTools = sync.OnceValues(e.loadUvTools)
	e.brewFormulae = sync.OnceValues(e.loadBrewFormulae)
	e.pipPkgs = sync.OnceValues(e.loadPipPkgs)
	for _, def := range nodeManagerDefs {
		if !hasBinary(string(def.kind)) {
			continue
		}
		e.node[def.kind] = &nodeManager{
			binDir: sync.OnceValues(func() (string, error) { return def.binDir(e) }),
			pkgs:   sync.OnceValues(func() (map[string]bool, error) { return def.packages(e) }),
		}
	}
	return e
}

// Prewarm kicks off the requested detection loaders concurrently so later
// lookups are already populated (the lazy loaders dedupe with on-demand
// callers).
func (e *Env) Prewarm(needs agentspec.PrewarmNeeds) {
	if needs.Node {
		for _, m := range e.node {
			go m.binDir()
			go m.pkgs()
		}
	}
	if needs.Uv {
		go e.uvTools()
	}
	if needs.Brew {
		go e.brewFormulae()
	}
	if needs.Pip {
		go e.pipPkgs()
	}
	if needs.VSCode {
		go e.getCodeExts()
	}
}

// Capability accessors (the four flags the resolver reads directly).
func (e *Env) HasBrew() bool   { return e.hasBrew }
func (e *Env) HasPython() bool { return e.hasPython }
func (e *Env) HasUv() bool     { return e.hasUv }
func (e *Env) CodeCmd() string { return e.codeCmd }

func detectCodeCmd() string {
	for _, candidate := range []string{"code", "codium", "code-insiders"} {
		if hasBinary(candidate) {
			return candidate
		}
	}
	return ""
}

func (e *Env) baseCtx() context.Context {
	if e.ctx == nil {
		return context.Background()
	}
	return e.ctx
}

// Err reports the detection context's error, if canceled or expired.
func (e *Env) Err() error {
	return e.baseCtx().Err()
}

// probe runs one detection command and returns its stdout. The error is set only
// when it ran out of time: then what it would have said is unknown, which must
// not be mistaken for "not installed".
func (e *Env) probe(args ...string) (string, int, error) {
	out, exitCode, _, _ := runner.RunStdout(e.baseCtx(), args, e.Timeout)
	return out, exitCode, timeoutError(exitCode, args)
}

func timeoutError(exitCode int, args []string) error {
	if exitCode != runner.ExitCodeTimeout {
		return nil
	}
	return fmt.Errorf("`%s` ran out of time", strings.Join(args, " "))
}

// Limit bounds a lookup that takes its own context, as Timeout does for probes.
func (e *Env) Limit(ctx context.Context) (context.Context, context.CancelFunc) {
	if e.Timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, e.Timeout)
}

// HasBinary reports whether name resolves on PATH (cached).
func (e *Env) HasBinary(name string) bool {
	return e.binaryPath(name) != ""
}

func hasBinary(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func (e *Env) binaryPath(name string) string {
	if name == "" {
		return ""
	}
	e.mu.Lock()
	if path, ok := e.binPathCache[name]; ok {
		e.mu.Unlock()
		return path
	}
	e.mu.Unlock()
	path, err := exec.LookPath(name)
	if err != nil {
		path = ""
	} else {
		path = filepath.Clean(path)
	}
	e.mu.Lock()
	e.binPathCache[name] = path
	e.mu.Unlock()
	return path
}

// HasNodeManager reports whether the given node manager kind is installed.
func (e *Env) HasNodeManager(kind agents.Kind) bool {
	return e.node[kind] != nil
}

// HasAnyNodeManager reports whether at least one global node package manager
// (npm, pnpm, yarn, or bun) is installed.
func (e *Env) HasAnyNodeManager() bool {
	return len(e.node) > 0
}

func (e *Env) nodeBinDir(kind agents.Kind) (string, error) {
	if m := e.node[kind]; m != nil {
		return m.binDir()
	}
	return "", nil
}

// NodeManagerHasPackage reports whether the manager's global list contains pkg.
func (e *Env) NodeManagerHasPackage(kind agents.Kind, pkg string) (bool, error) {
	if m := e.node[kind]; m != nil {
		pkgs, err := m.pkgs()
		return pkgs[pkg], err
	}
	return false, nil
}

// NodeManagerForBinary returns the node manager whose global bin dir contains
// name. When several managers' bin dirs match (nested or symlinked layouts),
// the longest bin dir path wins as the most specific; an exact tie or no match
// returns "". The error reports bin dirs that are unknown; the answer then only
// covers the others.
func (e *Env) NodeManagerForBinary(name string) (agents.Kind, error) {
	binPath := e.binaryPath(name)
	if binPath == "" {
		return "", nil
	}
	// Canonicalize the binary's location once: its dir as PATH names it, plus
	// the dir of the fully resolved binary (a manager shim is usually a symlink
	// into the manager's store). Each manager dir is then resolved at most once
	// instead of per comparison.
	binDir := filepath.Dir(binPath)
	resolvedBinDir := ""
	if resolvedPath := resolveSymlinkPath(binPath); resolvedPath != "" {
		resolvedBinDir = filepath.Dir(resolvedPath)
	} else {
		resolvedBinDir = resolveSymlinkPath(binDir)
	}
	// Probe installed node managers' global bin dirs concurrently so even
	// non-prewarmed callers pay max(managers) instead of their serial sum.
	dirs := make([]string, len(nodeManagerDefs))
	errs := make([]error, len(nodeManagerDefs))
	var wg sync.WaitGroup
	for i, def := range nodeManagerDefs {
		if !e.HasNodeManager(def.kind) {
			continue
		}
		wg.Go(func() {
			dirs[i], errs[i] = e.nodeBinDir(def.kind)
		})
	}
	wg.Wait()
	var best agents.Kind
	bestLen := -1
	for i, def := range nodeManagerDefs {
		dir := dirs[i]
		if dir == "" || !binDirMatches(dir, binDir, resolvedBinDir) {
			continue
		}
		if len(dir) > bestLen {
			best, bestLen = def.kind, len(dir)
		} else if len(dir) == bestLen {
			best = ""
		}
	}
	return best, errors.Join(errs...)
}

// binDirMatches reports whether a manager bin dir names the same directory as
// the binary's dir (binDir, as PATH looked it up) or its symlink-resolved form.
func binDirMatches(dir, binDir, resolvedBinDir string) bool {
	dir = filepath.Clean(dir)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(dir, binDir) || (resolvedBinDir != "" && strings.EqualFold(dir, resolvedBinDir))
	}
	if dir == binDir || dir == resolvedBinDir {
		return true
	}
	resolvedDir := resolveSymlinkPath(dir)
	return resolvedDir != "" && (resolvedDir == binDir || resolvedDir == resolvedBinDir)
}

// NodeBinHasBinary reports whether the manager's global bin dir contains name.
func (e *Env) NodeBinHasBinary(kind agents.Kind, name string) (bool, error) {
	dir, err := e.nodeBinDir(kind)
	return binDirHasBinary(dir, name), err
}

// NodeManagerForPackage returns the unique node manager whose global package list
// contains pkg, or "" when absent or ambiguous. The error reports lists that are
// unknown; the answer then only covers the others.
func (e *Env) NodeManagerForPackage(pkg string) (agents.Kind, error) {
	if pkg == "" {
		return "", nil
	}
	found := make([]bool, len(nodeManagerDefs))
	errs := make([]error, len(nodeManagerDefs))
	var wg sync.WaitGroup
	for i, def := range nodeManagerDefs {
		if !e.HasNodeManager(def.kind) {
			continue
		}
		wg.Go(func() {
			found[i], errs[i] = e.NodeManagerHasPackage(def.kind, pkg)
		})
	}
	wg.Wait()
	matches := []agents.Kind{}
	for i, def := range nodeManagerDefs {
		if found[i] {
			matches = append(matches, def.kind)
		}
	}
	if len(matches) == 1 {
		return matches[0], errors.Join(errs...)
	}
	return "", errors.Join(errs...)
}

// loadNpmPrefix resolves npm's global prefix: from the environment / ~/.npmrc /
// the node binary's location when confidently derivable (see npmfs.go), else
// from `npm prefix -g`.
func (e *Env) loadNpmPrefix() (string, error) {
	if prefix := npmPrefixFast(); prefix != "" {
		return prefix, nil
	}
	out, exitCode, err := e.probe("npm", "prefix", "-g")
	if exitCode != 0 {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (e *Env) loadNpmBin() (string, error) {
	prefix, err := e.npmPrefix()
	if prefix == "" {
		return "", err
	}
	// On Unix-like systems, global binaries are installed under <prefix>/bin.
	// On Windows, global binaries are typically installed directly under <prefix>.
	if runtime.GOOS == "windows" {
		bin := filepath.Join(prefix, "bin")
		if info, err := os.Stat(bin); err == nil && info.IsDir() {
			return bin, nil
		}
		return prefix, nil
	}
	return filepath.Join(prefix, "bin"), nil
}

func (e *Env) loadNpmPkgs() (map[string]bool, error) {
	// Fast path: a directory listing of the global node_modules answers "is this
	// package installed" without a ~200ms `npm list` startup.
	if prefix, _ := e.npmPrefix(); prefix != "" {
		if pkgs := listGlobalNodePackages(globalNodeModulesDir(prefix)); pkgs != nil {
			return pkgs, nil
		}
	}
	// `npm list` exits nonzero for dependency problems (extraneous, invalid,
	// missing peers) while still printing the full JSON tree, so the exit code
	// is deliberately ignored; JSON parsing decides.
	out, _, err := e.probe("npm", "list", "-g", "--depth=0", "--json")
	if err != nil {
		return nil, err
	}
	var payload struct {
		Dependencies map[string]any `json:"dependencies"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		return nil, nil
	}
	pkgs := make(map[string]bool, len(payload.Dependencies))
	for name := range payload.Dependencies {
		pkgs[name] = true
	}
	return pkgs, nil
}

func (e *Env) loadPnpmPkgs() (map[string]bool, error) {
	// Like npm, `pnpm list` can exit nonzero yet still print usable JSON, so
	// the exit code is deliberately ignored; JSON parsing decides.
	out, _, err := e.probe("pnpm", "list", "-g", "--depth=0", "--json")
	if err != nil {
		return nil, err
	}
	type pnpmPayload struct {
		Dependencies map[string]any `json:"dependencies"`
	}
	pkgs := map[string]bool{}
	var list []pnpmPayload
	if err := json.Unmarshal([]byte(out), &list); err == nil {
		for _, entry := range list {
			for name := range entry.Dependencies {
				pkgs[name] = true
			}
		}
		return pkgs, nil
	}
	var single pnpmPayload
	if err := json.Unmarshal([]byte(out), &single); err != nil {
		return nil, nil
	}
	for name := range single.Dependencies {
		pkgs[name] = true
	}
	return pkgs, nil
}

func (e *Env) loadBunBin() (string, error) {
	if binDir, _ := bunDirsFast(); binDir != "" {
		return binDir, nil
	}
	return cmdBinDir("bun", "pm", "bin", "-g")(e)
}

func (e *Env) loadBunPkgs() (map[string]bool, error) {
	if _, globalDir := bunDirsFast(); globalDir != "" {
		if pkgs := bunPackagesFast(globalDir); pkgs != nil {
			return pkgs, nil
		}
	}
	return cmdPackageList("bun", "pm", "ls", "-g")(e)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func binDirHasBinary(binDir, name string) bool {
	if binDir == "" || name == "" {
		return false
	}
	candidates := []string{filepath.Join(binDir, name)}
	if runtime.GOOS == "windows" {
		candidates = append(candidates,
			filepath.Join(binDir, name+".exe"),
			filepath.Join(binDir, name+".cmd"),
			filepath.Join(binDir, name+".bat"),
		)
	}
	return slices.ContainsFunc(candidates, fileExists)
}

func resolveSymlinkPath(path string) string {
	if path == "" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	return filepath.Clean(resolved)
}

func parsePackageListOutput(out string) map[string]bool {
	pkgs := map[string]bool{}
	for token := range strings.FieldsSeq(out) {
		if name := parsePackageFromToken(token); name != "" {
			pkgs[name] = true
		}
	}
	return pkgs
}

func parsePackageFromToken(token string) string {
	if token == "" {
		return ""
	}
	token = strings.Trim(token, "\"'`,")
	token = strings.TrimRight(token, "):,")
	token = strings.TrimLeft(token, "(")
	if !strings.Contains(token, "@") {
		return ""
	}
	idx := strings.LastIndex(token, "@")
	if idx <= 0 || idx == len(token)-1 {
		return ""
	}
	return token[:idx]
}

// UvHas reports whether a uv tool is installed (name-normalized).
func (e *Env) UvHas(pkg string) (bool, error) {
	tools, err := e.uvTools()
	return tools[normalizePipName(pkg)], err
}

func (e *Env) loadUvTools() (map[string]bool, error) {
	if !e.hasUv {
		return nil, nil
	}
	out, exitCode, err := e.probe("uv", "tool", "list")
	if exitCode != 0 {
		return nil, err
	}
	names := map[string]bool{}
	for line := range strings.Lines(out) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "-") {
			continue
		}
		for name := range strings.FieldsSeq(trimmed) {
			names[normalizePipName(name)] = true
			break
		}
	}
	return names, nil
}

// Both uv and brew list one installed package per line, name first.
func firstColumn(out string) map[string]bool {
	names := map[string]bool{}
	for line := range strings.Lines(out) {
		for name := range strings.FieldsSeq(line) {
			names[name] = true
			break
		}
	}
	return names
}

// BrewHas reports whether a brew formula is installed.
func (e *Env) BrewHas(formula string) (bool, error) {
	formulae, err := e.brewFormulae()
	return formulae[formula], err
}

func (e *Env) loadBrewFormulae() (map[string]bool, error) {
	if !e.hasBrew {
		return nil, nil
	}
	// Fast path: an installed formula is a non-empty directory under the Cellar
	// (each subdirectory is an installed version), so one directory listing
	// replaces a `brew list` subprocess (~0.5s of Ruby startup). See brewfs.go.
	if formulae := cellarFormulae(brewCellarDir()); formulae != nil {
		return formulae, nil
	}
	// One `brew list` instead of a `brew list <formula>` per agent (brew is slow
	// to cold-start); each line is "<formula> <version> [more versions]".
	out, exitCode, err := e.probe("brew", "list", "--formula", "--versions")
	if exitCode != 0 {
		return nil, err
	}
	return firstColumn(out), nil
}

func normalizePipName(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "_", "-")
}

// PipHas reports whether a pip package is installed (name-normalized).
func (e *Env) PipHas(pkg string) (bool, error) {
	pkgs, err := e.pipPkgs()
	return pkgs[normalizePipName(pkg)], err
}

func (e *Env) loadPipPkgs() (map[string]bool, error) {
	if !e.hasPython {
		return nil, nil
	}
	// One `pip list` instead of a `pip show <pkg>` per agent. Names are normalized
	// (lowercase, "_"->"-") to match pip's own canonicalization. Unlike npm/pnpm,
	// a nonzero exit means pip itself failed, so it is treated as "no answer".
	out, exitCode, err := e.probe("python3", "-m", "pip", "list", "--format", "freeze")
	if exitCode != 0 {
		return nil, err
	}
	pkgs := map[string]bool{}
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if name, _, ok := strings.Cut(line, "=="); ok && name != "" {
			pkgs[normalizePipName(name)] = true
		}
	}
	return pkgs, nil
}

// VscodeHas reports whether a VS Code extension is installed (case-insensitive).
func (e *Env) VscodeHas(extID string) (bool, error) {
	exts, err := e.getCodeExts()
	_, ok := exts[strings.ToLower(strings.TrimSpace(extID))]
	return ok, err
}

// VscodeVersion returns the installed version of a VS Code extension, or "".
func (e *Env) VscodeVersion(extID string) string {
	exts, _ := e.getCodeExts()
	return exts[strings.ToLower(strings.TrimSpace(extID))]
}

func (e *Env) getCodeExts() (map[string]string, error) {
	e.codeExtsMu.Lock()
	defer e.codeExtsMu.Unlock()
	if !e.codeExtsLoaded {
		exts, err := e.loadCodeExtensions()
		if errors.Is(e.baseCtx().Err(), context.Canceled) {
			return nil, nil
		}
		e.codeExts, e.codeExtsErr = exts, err
		e.codeExtsLoaded = true
	}
	return e.codeExts, e.codeExtsErr
}

// RefreshCodeExtensions clears the cached VS Code extensions map so subsequent
// version lookups reflect extensions updated during this run.
func (e *Env) RefreshCodeExtensions() {
	e.codeExtsMu.Lock()
	e.codeExts = nil
	e.codeExtsLoaded = false
	e.codeExtsMu.Unlock()
}

func (e *Env) loadCodeExtensions() (map[string]string, error) {
	if e.codeCmd == "" {
		return nil, nil
	}
	// Fast path: read the extensions manifest VS Code itself maintains instead
	// of spawning its CLI (see vscodeext.go).
	if exts := readCodeExtensions(codeExtensionsDir(e.codeCmd)); exts != nil {
		return exts, nil
	}
	out, _, err := e.probe(e.codeCmd, "--list-extensions", "--show-versions")
	if err != nil {
		return nil, err
	}
	exts := map[string]string{}
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.LastIndex(line, "@")
		if idx <= 0 {
			continue
		}
		id := strings.ToLower(strings.TrimSpace(line[:idx]))
		if id == "" {
			continue
		}
		exts[id] = strings.TrimSpace(line[idx+1:])
	}
	return exts, nil
}

// HelpMatches reports whether `<binary> --help` succeeds and contains the given
// identifying substring (cached). An empty contains always matches.
func (e *Env) HelpMatches(binary, contains string) (bool, error) {
	if strings.TrimSpace(contains) == "" {
		return true, nil
	}
	if binary == "" {
		return false, nil
	}
	path := e.binaryPath(binary)
	cacheKey := binary + "\x00" + path + "\x00" + contains
	e.mu.Lock()
	if ok, found := e.helpChecks[cacheKey]; found {
		e.mu.Unlock()
		return ok, nil
	}
	e.mu.Unlock()

	args := []string{binary, "--help"}
	out, exitCode, _, _ := runner.Run(e.baseCtx(), args, e.Timeout)
	if err := timeoutError(exitCode, args); err != nil || e.baseCtx().Err() != nil {
		return false, err
	}
	ok := exitCode == 0 && strings.Contains(out, contains)

	e.mu.Lock()
	e.helpChecks[cacheKey] = ok
	e.mu.Unlock()
	return ok, nil
}

// PackageQuery identifies one node package version lookup.
type PackageQuery struct {
	Package string
	Spec    string // Empty means latest.
}

func versionSpec(spec string) string {
	if spec = strings.TrimSpace(spec); spec != "" {
		return spec
	}
	return "latest"
}

func packageQueryKey(pkg, spec string) string {
	return strings.TrimSpace(pkg) + "\x00" + versionSpec(spec)
}

// PrefetchLatest starts registry latest-version lookups for the given packages
// in the background, so the answers are (mostly) ready by the time resolution
// finishes and asks for them. Results land in the same memoized store
// NodeLatestVersion and PeekLatest read.
func (e *Env) PrefetchLatest(ctx context.Context, queries []PackageQuery) {
	for _, query := range queries {
		if pkg := strings.TrimSpace(query.Package); pkg != "" {
			go e.registryLatestOnce(ctx, pkg, query.Spec)
		}
	}
}

type latestFlight struct {
	once sync.Once
	v    string
}

// lookupFlight deduplicates concurrent lookups per key: the first caller runs
// query while concurrent callers wait for that same result. A successful
// (non-empty) flight stays memoized; a failed one is removed - identity-checked
// under the mutex so a newer retry flight is left alone - and a later call runs
// query again (a canceled prefetch must not poison the on-demand path).
func (e *Env) lookupFlight(key string, query func() string) string {
	e.mu.Lock()
	f, ok := e.latestFlight[key]
	if !ok {
		f = &latestFlight{}
		e.latestFlight[key] = f
	}
	e.mu.Unlock()
	f.once.Do(func() {
		f.v = query()
		if f.v == "" {
			e.mu.Lock()
			if e.latestFlight[key] == f {
				delete(e.latestFlight, key)
			}
			e.mu.Unlock()
		}
	})
	return f.v
}

func (e *Env) registryLatestOnce(ctx context.Context, pkg, spec string) string {
	key := packageQueryKey(pkg, spec)
	v := e.lookupFlight(key, func() string { return e.registryLatestVersion(ctx, pkg, spec) })
	if v != "" {
		e.mu.Lock()
		e.latestCache[key] = v
		e.mu.Unlock()
	}
	return v
}

// PeekLatest returns a node package spec's resolved version only if a lookup has
// already completed, never blocking or spawning.
func (e *Env) PeekLatest(pkg, spec string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.latestCache[packageQueryKey(pkg, spec)]
}

// NodeLatestVersion resolves a node package spec, memoized independently of the
// manager kind. Only successful results are cached.
func (e *Env) NodeLatestVersion(ctx context.Context, kind agents.Kind, pkg, spec string) string {
	pkg = strings.TrimSpace(pkg)
	if pkg == "" {
		return ""
	}
	key := packageQueryKey(pkg, spec)
	e.mu.Lock()
	v := e.latestCache[key]
	e.mu.Unlock()
	if v != "" {
		return v
	}
	if v := e.registryLatestOnce(ctx, pkg, spec); v != "" {
		return v
	}
	if ctx.Err() != nil {
		return ""
	}
	v = queryNodeLatestVersion(ctx, kind, pkg, spec)
	if v != "" {
		e.mu.Lock()
		e.latestCache[key] = v
		e.mu.Unlock()
	}
	return v
}

func queryNodeLatestVersion(ctx context.Context, kind agents.Kind, pkg, spec string) string {
	if ctx.Err() != nil {
		return ""
	}
	for _, def := range nodeManagerDefs {
		if def.kind != kind {
			continue
		}
		out, exitCode, _, _ := runner.RunStdout(ctx, def.latestArgs(pkg, spec), 0)
		if exitCode != 0 {
			return ""
		}
		return def.parseLatest(out)
	}
	return ""
}
