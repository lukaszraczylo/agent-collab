package cli

import (
	"context"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	scopeAdd     = "add"
	scopeRm      = "rm"
	scopeListSep = ", "
	// scopeMinArgs is the sub-command, the task id and one prefix.
	scopeMinArgs = 3
)

func (a *app) scopeCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("scope")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) < scopeMinArgs || (pos[0] != scopeAdd && pos[0] != scopeRm) {
		return a.usageError("usage: collab scope %s", commandDocs()["scope"].synopsis)
	}
	in := task.AmendInput{ID: pos[1]}
	if pos[0] == scopeAdd {
		in.Add = pos[2:]
	} else {
		in.Remove = pos[2:]
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	t, err := task.Amend(ctx, a.taskDeps(commonDir), a.env.Dir, in)
	if err != nil {
		return a.fail(err)
	}
	a.printf(a.env.Stdout, "%s: scope %s\n", t.ID, strings.Join(t.Scope, scopeListSep))
	a.warnLooseScope(ctx, t.BaseSHA, in.Add)
	return ExitOK
}
