package cli

import (
	"context"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	gateAdd = "add"
	// gateMinArgs is the sub-command, the task id and one gate name.
	gateMinArgs = 3
)

func (a *app) gateCmd(ctx context.Context, args []string) int {
	pos, code, ok := parse(a.newFlags("gate"), args)
	if !ok {
		return code
	}
	if len(pos) < gateMinArgs || pos[0] != gateAdd {
		return a.usageError("usage: collab gate %s", commandDocs()["gate"].synopsis)
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	t, err := task.AddGates(ctx, a.taskDeps(commonDir), a.env.Dir, pos[1], pos[2:])
	if err != nil {
		return a.fail(err)
	}
	a.printf(a.env.Stdout, "%s: extra gates %s\n", t.ID, strings.Join(t.Gates, scopeListSep))
	return ExitOK
}
