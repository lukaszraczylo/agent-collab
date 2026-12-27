package cli

import (
	"context"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/guard"
	"github.com/lukaszraczylo/agent-collab/internal/leftover"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	stateBounced = "bounced"
	stateSkipped = "skipped"
	stateHeld    = "held"
	detailIndent = "  "
	pathListSep  = ", "
)

func (a *app) landChecks() []check.Check {
	return []check.Check{
		leftover.Scope(a.env.Git),
		leftover.Markers(a.env.Git),
		guard.New(a.env.Git),
		leftover.Ratchet(a.env.Git, a.env.Sh),
	}
}

func (a *app) landCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("land")
	wait := fs.Bool("wait", false, "wait for another land run instead of failing")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	if commits := a.auditBase(ctx, a.registry(commonDir), commonDir, nil); len(commits) > 0 {
		a.printf(a.env.Stderr, "%s%s\n", warnPrefix, unjournalledLine(len(commits)))
	}
	// An interrupt cancels the run, so Land journals land-failed before the process exits.
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	// Notify would turn an ignored SIGHUP on again, and nohup must keep its effect.
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(ctx, signals...)
	defer stop()
	// The ahead run reports from its own goroutine, so every callback shares one lock.
	var mu sync.Mutex
	locked := func(f func()) {
		mu.Lock()
		defer mu.Unlock()
		f()
	}
	outcomes, err := queue.Land(ctx, a.env.Dir, queue.Options{
		Git: a.env.Git, Sh: a.env.Sh, Reg: a.registry(commonDir), Checks: a.landChecks(), Wait: *wait, IDs: pos,
		OnOutcome: func(o queue.Outcome) { locked(func() { a.printOutcome(o) }) },
		OnGate:    func(g queue.GateStart) { locked(func() { a.printGateStart(g) }) },
		OnReuse:   func(r queue.GateReuse) { locked(func() { a.printGateReuse(r) }) },
		OnWarn:    func(m string) { locked(func() { a.printWarn(m) }) },
		OnAhead:   func(e queue.AheadEvent) { locked(func() { a.printAhead(e) }) },
	})
	// A landing can end the work of a spawned session, and no stop of it follows.
	if rerr := a.retireFinished(context.WithoutCancel(ctx), commonDir); rerr != nil {
		a.warn(rerr)
	}
	if err != nil {
		return a.fail(err)
	}
	if len(outcomes) == 0 {
		a.printf(a.env.Stdout, "queue is empty\n")
		return ExitOK
	}
	return landExit(outcomes)
}

const conflictHint = "run collab sync in the task worktree; for a resolved merge of the base it prints the remedy"

// landExit is ExitIncomplete when a task conflicted, was rejected, bounced or is held; skipped tasks do not count.
func landExit(outcomes []queue.Outcome) int {
	for _, o := range outcomes {
		if len(o.Held) > 0 {
			return ExitIncomplete
		}
		switch o.State {
		case registry.StateConflict, registry.StateRejected, registry.StateActive:
			return ExitIncomplete
		}
	}
	return ExitOK
}

// outcomeLabel names an outcome; a task that stays queued is held when protected paths hold it, else skipped.
func outcomeLabel(o queue.Outcome) string {
	switch {
	case len(o.Held) > 0:
		return stateHeld
	case o.State == registry.StateLanded, o.State == registry.StateConflict, o.State == registry.StateRejected:
		return string(o.State)
	case o.State == registry.StateActive:
		return stateBounced
	default:
		return stateSkipped
	}
}

// printGateStart tells the operator which gate runs and where its output goes.
func (a *app) printGateStart(g queue.GateStart) {
	a.printf(a.env.Stderr, errPrefix+"%s: gate %d/%d %s (log: %s)\n", g.Task, g.N, g.Total, g.Command, g.Log)
}

// printGateReuse tells the operator that a green record replaced the gates of a task.
func (a *app) printGateReuse(r queue.GateReuse) {
	a.printf(a.env.Stderr, errPrefix+"%s: gates reused (green record %s)\n", r.Task, short(r.Record))
}

// printAhead tells the operator about a step of the automatic verify-ahead run.
func (a *app) printAhead(e queue.AheadEvent) {
	line := e.Event + ": " + e.Task
	switch e.Event {
	case queue.EventAheadStarted:
		line += " on " + short(e.BaseTip) + " behind " + e.Behind
	case queue.EventAheadFinished:
		line = e.Event + ": " + e.Task + " " + e.Result + " in " + e.Duration.Round(time.Second).String()
		if e.Reason != "" {
			line += " (" + e.Reason + ")"
		}
	default:
		line += " (" + e.Reason + ")"
	}
	a.printf(a.env.Stderr, errPrefix+"%s\n", line)
}

// printOutcome prints one outcome as soon as it settles, so a long run shows its progress.
func (a *app) printOutcome(o queue.Outcome) {
	line := o.Task + ": " + outcomeLabel(o)
	if o.Head != "" {
		line += " at " + short(o.Head)
	}
	a.printf(a.env.Stdout, "%s\n", line)
	a.printOutcomeFacts(o)
	if o.State == registry.StateConflict {
		a.printf(a.env.Stdout, "%s%s\n", detailIndent, conflictHint)
	}
	if o.Detail == "" {
		return
	}
	for l := range strings.SplitSeq(strings.TrimRight(o.Detail, "\n"), "\n") {
		a.printf(a.env.Stdout, "%s%s\n", detailIndent, l)
	}
}

// printOutcomeFacts prints the reason class, the timing, protected paths and waived findings of an outcome.
func (a *app) printOutcomeFacts(o queue.Outcome) {
	indent := func(format string, v ...any) { a.printf(a.env.Stdout, detailIndent+format+"\n", v...) }
	switch {
	case o.State == registry.StateRejected && o.Class != "":
		indent("reason: %s: %s", o.Class, o.Reason)
	case o.State == registry.StateActive && o.Class != "":
		indent("cause: %s", o.Class)
	}
	if o.Timing != "" {
		indent("timing: %s", o.Timing)
	}
	if len(o.Protected) > 0 {
		indent("protected-landed: %s", strings.Join(o.Protected, pathListSep))
	}
	for _, f := range o.Waived {
		indent("waived: %s %s in %s: %s", f.Check, f.Path, f.Commit, f.Reason)
	}
}

// printWarn prints a problem that did not stop the run.
func (a *app) printWarn(msg string) {
	a.printf(a.env.Stderr, "%s%s\n", warnPrefix, msg)
}
