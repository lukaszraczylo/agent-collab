package cli

import (
	"context"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/guard"
	"github.com/lukaszraczylo/agent-collab/internal/leftover"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	stateBounced = "bounced"
	stateSkipped = "skipped"
	detailIndent = "  "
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
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	outcomes, err := queue.Land(ctx, a.env.Dir, queue.Options{
		Git: a.env.Git, Sh: a.env.Sh, Reg: a.registry(commonDir), Checks: a.landChecks(), Wait: *wait, IDs: pos,
		OnOutcome: a.printOutcome, OnGate: a.printGateStart, OnReuse: a.printGateReuse,
	})
	if err != nil {
		return a.fail(err)
	}
	if len(outcomes) == 0 {
		a.printf(a.env.Stdout, "queue is empty\n")
		return ExitOK
	}
	return landExit(outcomes)
}

// landExit is ExitIncomplete when a task conflicted, was rejected or bounced; skipped tasks do not count.
func landExit(outcomes []queue.Outcome) int {
	for _, o := range outcomes {
		switch o.State {
		case registry.StateConflict, registry.StateRejected, registry.StateActive:
			return ExitIncomplete
		}
	}
	return ExitOK
}

// outcomeLabel names an outcome; any state other than the four the queue sets is a skipped task.
func outcomeLabel(s registry.State) string {
	switch s {
	case registry.StateLanded, registry.StateConflict, registry.StateRejected:
		return string(s)
	case registry.StateActive:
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

// printOutcome prints one outcome as soon as it settles, so a long run shows its progress.
func (a *app) printOutcome(o queue.Outcome) {
	line := o.Task + ": " + outcomeLabel(o.State)
	if o.Head != "" {
		line += " at " + short(o.Head)
	}
	a.printf(a.env.Stdout, "%s\n", line)
	if o.Detail == "" {
		return
	}
	for l := range strings.SplitSeq(strings.TrimRight(o.Detail, "\n"), "\n") {
		a.printf(a.env.Stdout, "%s%s\n", detailIndent, l)
	}
}
