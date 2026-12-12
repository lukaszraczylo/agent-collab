package cli

import (
	"context"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/task"
)

func (a *app) adoptCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("adopt")
	var scopes stringList
	fs.Var(&scopes, "scope", "path prefix the task claims (repeatable)")
	ref := fs.String("branch", "", "existing branch or commit to adopt")
	owner := fs.String("owner", "", "task owner; default $COLLAB_OWNER, then $USER")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) != 1 {
		return a.usageError("adopt needs exactly one task id")
	}
	if *ref == "" {
		return a.usageError("adopt needs --branch <ref>")
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	t, err := task.Adopt(ctx, a.taskDeps(commonDir), a.env.Dir, task.AdoptInput{
		ID: pos[0], Ref: *ref, Owner: a.owner(*owner), Scope: scopes,
	})
	if err != nil {
		return a.fail(err)
	}
	sha, err := a.env.Git.Run(ctx, t.Worktree, "rev-parse", "HEAD")
	if err != nil {
		return a.fail(err)
	}
	a.printf(a.env.Stdout, "%s\n", t.Worktree)
	a.printf(a.env.Stderr, "collab: adopted %s on %s from %s (%s), base %s, scope %s\n",
		t.ID, t.Branch, *ref, short(sha), short(t.BaseSHA), strings.Join(t.Scope, ", "))
	a.warnLooseScope(ctx, t.BaseSHA, t.Scope)
	return ExitOK
}
