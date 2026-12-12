package cli

import (
	"context"

	"github.com/lukaszraczylo/agent-collab/internal/task"
)

func (a *app) unsubmitCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("unsubmit")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) != 1 {
		return a.usageError("unsubmit needs exactly one task id")
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	t, err := task.Unsubmit(ctx, a.taskDeps(commonDir), a.env.Dir, pos[0])
	if err != nil {
		return a.fail(err)
	}
	a.printf(a.env.Stdout, "%s: unsubmitted; run collab submit when it is ready\n", t.ID)
	return ExitOK
}
