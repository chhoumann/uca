// Update orchestration: resolve agents, batch node updates, run commands,
// and stream lifecycle events to the optional live UI.
package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/agentspec"
	"github.com/chhoumann/uca/internal/detect"
	"github.com/chhoumann/uca/internal/runner"
	"github.com/chhoumann/uca/internal/ui"
	"github.com/chhoumann/uca/internal/vercache"
	"github.com/chhoumann/uca/internal/version"
	"golang.org/x/term"
)

// verCache memoizes version-command output across runs. A stable shim can
// point at a new installation, so always refresh after a mutation.
var verCache *vercache.Cache

func shouldShowUI(opts options) bool {
	return !opts.Quiet && !opts.JSON && !ui.IsDumb() && term.IsTerminal(int(os.Stdout.Fd()))
}

func runAll(ctx context.Context, selected []agents.Agent, env *detect.Env, opts options, uiEnabled bool) []result {
	if uiEnabled {
		return runAllWithUI(ctx, selected, env, opts)
	}
	return runAllWithEvents(ctx, selected, env, opts, nil)
}

type managerLocker struct {
	mu    sync.Mutex
	locks map[agents.Kind]*sync.Mutex
}

func newManagerLocker() *managerLocker {
	return &managerLocker{locks: map[agents.Kind]*sync.Mutex{}}
}

func (l *managerLocker) lock(kind agents.Kind) func() {
	if kind == "" {
		return func() {}
	}
	l.mu.Lock()
	m, ok := l.locks[kind]
	if !ok {
		m = &sync.Mutex{}
		l.locks[kind] = m
	}
	l.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func effectiveConcurrency(opts options, numTasks int) int {
	if opts.Serial {
		return 1
	}
	if opts.Safe && opts.Concurrency <= 0 {
		return 1
	}
	if opts.Concurrency > 0 {
		return opts.Concurrency
	}
	if numTasks <= 0 {
		return 1
	}
	return numTasks
}

type agentWork struct {
	agentspec.Resolved
	index  int
	res    result
	before <-chan string
}

type updateTask []*agentWork

func (task updateTask) command() []string {
	if len(task) == 1 {
		return task[0].Cmd
	}
	pkgs := make([]string, 0, len(task))
	for _, work := range task {
		pkgs = append(pkgs, work.Pkg)
	}
	slices.Sort(pkgs)
	return agentspec.NodeBatchUpdateCommand(task[0].Method, slices.Compact(pkgs))
}

func (w *agentWork) emit(events chan<- updateEvent, phase string) {
	if events != nil {
		events <- updateEvent{Index: w.index, Phase: phase, Result: w.res, Time: time.Now(), Show: w.Cmd != nil || w.Reason == agents.ReasonManualInstall || w.Reason == agents.ReasonTimeout}
	}
}

func runAllWithEvents(ctx context.Context, selected []agents.Agent, env *detect.Env, opts options, events chan<- updateEvent) []result {
	works := make([]agentWork, len(selected))
	if opts.DryRun {
		previewCtx := ctx
		if opts.Timeout > 0 {
			var cancel context.CancelFunc
			previewCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
			defer cancel()
		}
		tasks := plan(previewCtx, selected, env, works, events, nil)
		preview(previewCtx, tasks, env, opts, events)
	} else {
		execute(ctx, selected, env, opts, works, events)
	}
	results := make([]result, len(works))
	for i := range works {
		results[i] = works[i].res
	}
	return results
}

// plan resolves independent agents concurrently. When running in parallel,
// non-node commands can start immediately. Node ownership and batching need
// the full selection before any global install can change it.
func plan(ctx context.Context, selected []agents.Agent, env *detect.Env, works []agentWork, events chan<- updateEvent, early chan<- updateTask) []updateTask {
	remaining := make([]*agentWork, len(works))
	var wg sync.WaitGroup
	for i, a := range selected {
		wg.Go(func() {
			w := &works[i]
			w.index = i
			if !errors.Is(ctx.Err(), context.Canceled) {
				w.Resolved, w.before = resolveWithVersion(ctx, a, env)
			}
			w.res = result{Agent: a, Method: w.Method, Explain: w.Detail, UpdateCmd: cmdString(w.Cmd)}
			if w.Cmd == nil {
				w.res.Status = agents.StatusSkipped
				w.res.Reason = w.Reason
				switch {
				case errors.Is(ctx.Err(), context.Canceled) || w.Reason == agents.ReasonCanceled:
					// The user interrupted detection, so its verdict means nothing.
					w.res.Reason = agents.ReasonCanceled
				case w.res.Reason == "":
					w.res.Reason = agents.ReasonMissing
				}
			}
			w.emit(events, agents.PhaseDetect)
			if w.Cmd == nil {
				w.emit(events, agents.PhaseFinish)
			} else if early != nil && !agentspec.IsNodeKind(w.Method) {
				early <- updateTask{w}
			} else {
				remaining[i] = w
			}
		})
	}
	wg.Wait()
	return buildTasks(remaining)
}

func buildTasks(works []*agentWork) []updateTask {
	var tasks []updateTask
	groups := map[agents.Kind]int{}
	for _, w := range works {
		if w == nil {
			continue
		}
		if w.Batchable {
			if idx, ok := groups[w.Method]; ok {
				tasks[idx] = append(tasks[idx], w)
				continue
			}
			groups[w.Method] = len(tasks)
		}
		tasks = append(tasks, updateTask{w})
	}
	return tasks
}

func preview(ctx context.Context, tasks []updateTask, env *detect.Env, opts options, events chan<- updateEvent) {
	var wg sync.WaitGroup
	for _, task := range tasks {
		wg.Go(func() {
			pending, _ := prepare(ctx, task, env, opts, events)
			for _, w := range pending {
				w.res.Status = agents.StatusDryRun
				if w.res.After == "" {
					w.res.TargetUnknown = true
					w.res.After = w.res.Before
				}
				w.emit(events, agents.PhaseFinish)
			}
		})
	}
	wg.Wait()
}

func execute(ctx context.Context, selected []agents.Agent, env *detect.Env, opts options, works []agentWork, events chan<- updateEvent) {
	locker := newManagerLocker()
	tasks := make(chan updateTask, len(works))
	var wg sync.WaitGroup
	for range min(effectiveConcurrency(opts, len(works)), len(works)) {
		wg.Go(func() {
			for task := range tasks {
				pending, cmd := prepare(ctx, task, env, opts, events)
				if len(pending) == 0 {
					continue
				}
				runTask(ctx, pending, cmd, env, opts, locker, events)
			}
		})
	}
	var early chan<- updateTask
	if !opts.Serial {
		early = tasks
	}
	for _, task := range plan(ctx, selected, env, works, events, early) {
		tasks <- task
	}
	close(tasks)
	wg.Wait()
}

// prepare reads each package independently. Missing exact metadata fails
// open, so a failed lookup never prevents an update.
func prepare(ctx context.Context, task updateTask, env *detect.Env, opts options, events chan<- updateEvent) (updateTask, []string) {
	var wg sync.WaitGroup
	for _, w := range task {
		wg.Go(func() {
			var latest string
			looked := opts.DryRun
			if (opts.DryRun && (agentspec.IsNodeKind(w.Method) || w.Method == agents.KindVSCode)) ||
				(events != nil && agentspec.IsNodeKind(w.Method)) {
				limited, cancel := env.Limit(ctx)
				latest = w.Latest(limited, env)
				looked = looked || limited.Err() != nil
				cancel()
			}
			w.res.Before = <-w.before
			w.res.After = version.FormatWithToken(w.res.Before, latest)
			if !opts.Force && ctx.Err() == nil && w.upToDate(ctx, env, latest, looked) {
				w.res.After = w.res.Before
				w.res.Status = agents.StatusUnchanged
				w.res.Explain = appendHint(w.res.Explain, "already at latest; use --force to run the update anyway")
				w.emit(events, agents.PhaseFinish)
			}
		})
	}
	wg.Wait()
	pending := slices.DeleteFunc(task, func(w *agentWork) bool { return w.res.Status == agents.StatusUnchanged })
	if len(pending) == 0 {
		return nil, nil
	}
	cmd := pending.command()
	display := cmdString(cmd)
	for _, w := range pending {
		w.res.UpdateCmd = display
	}
	return pending, cmd
}

func (w *agentWork) upToDate(ctx context.Context, env *detect.Env, latest string, looked bool) bool {
	installed := w.Installed(env)
	if installed == "" {
		return false
	}
	spec := strings.TrimSpace(w.Version)
	if token, ok := version.ExtractToken(spec); ok && token == spec {
		// Exact pins may request a downgrade.
		return version.Compare(installed, spec) == 0
	}
	if latest == "" && !looked {
		if w.Method == agents.KindBun {
			// A no-op bun install is faster than another network round trip.
			latest = env.PeekLatest(w.Pkg, spec)
		} else {
			limited, cancel := env.Limit(ctx)
			defer cancel()
			latest = w.Latest(limited, env)
		}
	}
	return compareVersions(installed, latest) == checkUpToDate
}

func runTask(ctx context.Context, task updateTask, cmd []string, env *detect.Env, opts options, locker *managerLocker, events chan<- updateEvent) {
	unlock := locker.lock(task[0].LockKey())
	for _, w := range task {
		w.emit(events, agents.PhaseStart)
	}
	batch := runUpdateCmd(ctx, cmd, opts.Timeout)
	var retries []commandResult
	if batch.code != 0 && len(task) > 1 {
		retries = make([]commandResult, len(task))
		for i, w := range task {
			retries[i] = runUpdateCmd(ctx, w.Cmd, opts.Timeout)
			w.res.After = getVersion(ctx, w.res.Agent, env, w.Resolved, true)
		}
	} else {
		if task[0].Method == agents.KindVSCode && batch.code == 0 {
			env.RefreshCodeExtensions()
		}
		var wg sync.WaitGroup
		for _, w := range task {
			wg.Go(func() { w.res.After = getVersion(ctx, w.res.Agent, env, w.Resolved, true) })
		}
		wg.Wait()
	}
	unlock()

	for i, w := range task {
		res := &w.res
		outcome := batch
		if retries != nil {
			outcome = retries[i]
			res.Explain = appendHint(res.Explain, "batch update failed; retrying individually")
			outcome.log = retryLog(batch.log, outcome.log)
		}
		res.Duration = outcome.duration
		res.Log = outcome.log
		if outcome.code != 0 {
			setFailureResult(res, outcome.code, outcome.cmd, outcome.detail, opts.Timeout)
		} else if res.Before != "" && res.After != "" && version.Same(res.Before, res.After) {
			res.Status = agents.StatusUnchanged
		} else {
			res.Status = agents.StatusUpdated
		}
		w.emit(events, agents.PhaseFinish)
	}
}

func retryLog(batch, individual string) string {
	batch = strings.TrimRight(batch, "\n")
	individual = strings.TrimSpace(individual)
	if strings.TrimSpace(batch) == "" || strings.TrimSpace(batch) == individual {
		return individual
	}
	if individual == "" {
		return batch
	}
	return batch + "\n\n(uca) retrying individually after batch failure\n" + individual
}

type updateEvent struct {
	Index  int
	Phase  string
	Result result
	Time   time.Time
	Show   bool
}

func runAllWithUI(ctx context.Context, selected []agents.Agent, env *detect.Env, opts options) []result {
	// Room for every agent's detect, start, and finish events: workers never
	// wait for the terminal.
	events := make(chan updateEvent, len(selected)*3)
	var results []result
	go func() {
		defer close(events)
		results = runAllWithEvents(ctx, selected, env, opts, events)
	}()

	rows := make([]ui.Row, len(selected))
	for i, agent := range selected {
		rows[i].Name = agent.Name
	}
	detected := 0
	start := time.Now()
	r := ui.NewRenderer(os.Stdout)
	ui.Animate(r, events, func(ev updateEvent) {
		if ev.Phase == agents.PhaseDetect {
			detected++
		}
		ui.ApplyEvent(&rows[ev.Index], toUIEvent(ev))
	}, func() []string {
		return r.Frame(rows, start, detected)
	}, func() []string {
		return r.Table(rows, r.LineWidth(), time.Now())
	})
	return results
}

// toUIEvent adapts the orchestrator's updateEvent into the dashboard's flat
// view-model so internal/ui need not depend on the result/options types.
func toUIEvent(ev updateEvent) ui.Event {
	out := ui.Event{
		Index:    ev.Index,
		Phase:    ev.Phase,
		Status:   outcome(ev.Result),
		Before:   ev.Result.Before,
		After:    ev.Result.After,
		Duration: ev.Result.Duration,
		Time:     ev.Time,
		Show:     ev.Show,
	}
	switch {
	case ev.Result.TargetUnknown:
		out.After = "latest"
	case ev.Phase == agents.PhaseFinish && out.Status == ui.StatusManual:
		out.Note = manualNote
	case ev.Phase == agents.PhaseFinish && out.Status == ui.StatusUnknown:
		out.Note = timeoutNote
	case ev.Phase == agents.PhaseFinish && out.Status == ui.StatusUnreadable:
		out.After = "unknown"
	case out.Status == agents.StatusUpdated && out.Before == "" && out.After == "":
		out.Before = noVersion
	}
	return out
}

const (
	manualNote = "no supported updater found"
	noVersion  = "version unknown"
	// timeoutNote belongs to an agent whose installer could not be looked up in time.
	timeoutNote = "ran out of time finding its installer"
	timeoutHelp = "uca could not tell how to update them; use a longer --timeout"
)

// outcome is the status shown to people. It splits cases that JSON lumps
// together, and does not call an update done when the agent could say which
// version it is before, but not after.
func outcome(res result) agents.Status {
	switch {
	case res.Status == agents.StatusSkipped && res.Reason == agents.ReasonManualInstall:
		return ui.StatusManual
	case res.Status == agents.StatusSkipped && res.Reason == agents.ReasonTimeout:
		return ui.StatusUnknown
	case res.Reason == agents.ReasonCanceled:
		return ui.StatusCanceled
	case res.Status == agents.StatusUpdated && res.Before != "" && res.After == "":
		return ui.StatusUnreadable
	}
	return res.Status
}

// canPrefetchVersion reports whether agent.VersionCmd is guaranteed to be the
// version command whenever the agent resolves to an update, so it can safely
// start concurrently with package-manager detection.
func canPrefetchVersion(agent agents.Agent, env *detect.Env) bool {
	if agent.Binary == "" || len(agent.VersionCmd) == 0 {
		return false
	}
	if !env.HasBinary(agent.Binary) {
		return false
	}
	for _, s := range agent.Strategies {
		if s.Binary != "" || len(s.VersionCmd) > 0 || s.Kind == agents.KindVSCode {
			return false
		}
	}
	return true
}

// resolveWithVersion overlaps unambiguous CLI startups with manager detection.
func resolveWithVersion(ctx context.Context, a agents.Agent, env *detect.Env) (agentspec.Resolved, <-chan string) {
	before := make(chan string, 1)
	eager := ctx.Err() == nil && canPrefetchVersion(a, env)
	var cancel context.CancelFunc
	if eager {
		var probe context.Context
		probe, cancel = context.WithCancel(ctx)
		go func() {
			defer cancel()
			before <- runVersionCmd(probe, a.VersionCmd, env.Timeout, !a.DisableVersionCache, false)
		}()
	}
	resolved := agentspec.Resolve(a, env)
	if resolved.Cmd == nil {
		if eager {
			cancel()
		}
		return resolved, nil
	}
	if !eager {
		go func() { before <- getVersion(ctx, a, env, resolved, false) }()
	}
	return resolved, before
}

func getVersion(ctx context.Context, agent agents.Agent, env *detect.Env, resolved agentspec.Resolved, refresh bool) string {
	if resolved.Method == agents.KindVSCode {
		return resolved.Installed(env)
	}
	cmd := resolved.VersionCmd
	if len(cmd) == 0 && (agent.Binary == "" || env.HasBinary(agent.Binary)) {
		cmd = agent.VersionCmd
	}
	return runVersionCmd(ctx, cmd, env.Timeout, !agent.DisableVersionCache, refresh)
}

func runVersionCmd(ctx context.Context, args []string, timeout time.Duration, useCache, refresh bool) string {
	if len(args) == 0 {
		return ""
	}
	if useCache && !refresh {
		if v, ok := verCache.Get(args); ok {
			return v
		}
	}
	out, code, _, _ := runner.Run(ctx, args, timeout)
	if ctx.Err() != nil {
		return ""
	}
	var v string
	if code == 0 {
		v = version.ParseOutput(out)
	}
	if useCache {
		verCache.Put(args, v)
	}
	return v
}

type commandResult struct {
	cmd         []string
	log, detail string
	code        int
	duration    time.Duration
}

func runUpdateCmd(ctx context.Context, args []string, timeout time.Duration) commandResult {
	out, code, duration, _ := runner.Run(ctx, args, timeout)
	res := commandResult{cmd: args, log: out, detail: out, code: code, duration: duration}
	if code != 0 && shouldRetryNpm(args, out) {
		cleanupMsg := cleanupNpmENotEmpty(out)
		retryOut, retryCode, retryDuration, _ := runner.Run(ctx, args, timeout)
		res.log = formatRetryOutput(out, cleanupMsg, retryOut)
		if strings.TrimSpace(retryOut) != "" {
			res.detail = retryOut
		}
		res.code = retryCode
		res.duration += retryDuration
	}
	return res
}
