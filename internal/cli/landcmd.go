package cli

import (
	"context"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/guard"
	"github.com/lukaszraczylo/agent-collab/internal/leftover"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	stateBounced = "bounced"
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
	fs := a.newFlags("land", "[--wait]")
	wait := fs.Bool("wait", false, "wait for another land run instead of failing")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return a.usageError("land takes no arguments")
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	outcomes, err := queue.Land(ctx, a.env.Dir, queue.Options{
		Git: a.env.Git, Sh: a.env.Sh, Reg: a.registry(commonDir), Checks: a.landChecks(), Wait: *wait,
	})
	a.printOutcomes(outcomes)
	if err != nil {
		return a.fail(err)
	}
	if len(outcomes) == 0 {
		a.printf(a.env.Stdout, "queue is empty\n")
		return ExitOK
	}
	for _, o := range outcomes {
		if o.State != registry.StateLanded {
			return ExitIncomplete
		}
	}
	return ExitOK
}

func (a *app) printOutcomes(outcomes []queue.Outcome) {
	for _, o := range outcomes {
		state := string(o.State)
		if o.State == registry.StateActive {
			state = stateBounced
		}
		line := o.Task + ": " + state
		if o.Head != "" {
			line += " at " + short(o.Head)
		}
		a.printf(a.env.Stdout, "%s\n", line)
		if o.Detail == "" {
			continue
		}
		for l := range strings.SplitSeq(strings.TrimRight(o.Detail, "\n"), "\n") {
			a.printf(a.env.Stdout, "%s%s\n", detailIndent, l)
		}
	}
}
