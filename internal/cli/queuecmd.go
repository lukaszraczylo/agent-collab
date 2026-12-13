package cli

import (
	"context"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	queueMove = "move"
	// queueMoveArgs is the sub-command, the task id and the position.
	queueMoveArgs = 3
	// queueMoveAfterArgs adds the task to go after.
	queueMoveAfterArgs = 4
)

func (a *app) queueCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("queue")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) < queueMoveArgs || pos[0] != queueMove {
		return a.queueUsage()
	}
	id, where := pos[1], pos[2]
	var other string
	want := queueMoveArgs
	if where == task.MoveAfter {
		want = queueMoveAfterArgs
		if len(pos) == queueMoveAfterArgs {
			other = pos[queueMoveAfterArgs-1]
		}
	}
	if len(pos) != want {
		return a.queueUsage()
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	order, err := task.QueueMove(ctx, a.taskDeps(commonDir), a.env.Dir, id, where, other)
	if err != nil {
		return a.fail(err)
	}
	a.printf(a.env.Stdout, "%s: moved to %d of %d; queue: %s\n", id, indexIn(order, id)+1, len(order), strings.Join(order, " "))
	return ExitOK
}

func (a *app) queueUsage() int {
	return a.usageError("usage: collab queue %s", commandDocs()["queue"].synopsis)
}

func indexIn(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}
