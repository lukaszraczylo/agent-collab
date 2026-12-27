package cli

import (
	"context"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/task"
)

// scopePropose as the only --scope value asks for a proposal instead of an adoption.
const scopePropose = "propose"

func (a *app) adoptCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("adopt")
	var scopes stringList
	fs.Var(&scopes, "scope", "path prefix the task claims (repeatable)")
	ref := fs.String("branch", "", "existing branch or commit to adopt; with --fetch, the branch on the remote")
	owner := fs.String("owner", "", "task owner; default $COLLAB_OWNER, then $USER")
	remote := fs.String("fetch", "", "fetch --branch from this remote first and adopt the fetched tip")
	var gates stringList
	fs.Var(&gates, "gate", gateUsage)
	propose := fs.Bool("propose", false, "print a candidate scope for the branch and exit without adopting")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if *ref == "" {
		return a.usageError("adopt needs --branch <ref>")
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	if *propose || (len(scopes) == 1 && scopes[0] == scopePropose) {
		return a.proposeScope(ctx, commonDir, *remote, *ref)
	}
	if len(pos) != 1 {
		return a.usageError("adopt needs exactly one task id")
	}
	t, err := task.Adopt(ctx, a.taskDeps(commonDir), a.env.Dir, task.AdoptInput{
		ID: pos[0], Ref: *ref, Owner: a.owner(*owner), Remote: *remote, Scope: scopes, Gates: gates,
	})
	if err != nil {
		return a.fail(err)
	}
	sha, err := a.env.Git.Run(ctx, t.Worktree, "rev-parse", "HEAD")
	if err != nil {
		return a.fail(err)
	}
	from := *ref
	if *remote != "" {
		from = *remote + " " + *ref
	}
	a.printf(a.env.Stdout, "%s\n", t.Worktree)
	a.printf(a.env.Stderr, "collab: adopted %s on %s from %s (%s), base %s, scope %s\n",
		t.ID, t.Branch, from, short(sha), short(t.BaseSHA), strings.Join(t.Scope, ", "))
	a.warnLooseScope(ctx, t.BaseSHA, t.Scope)
	return ExitOK
}

func (a *app) proposeScope(ctx context.Context, commonDir, remote, ref string) int {
	prop, err := task.Propose(ctx, a.taskDeps(commonDir), a.env.Dir, task.ProposeInput{Ref: ref, Remote: remote})
	if err != nil {
		return a.fail(err)
	}
	a.printf(a.env.Stdout, "proposed scope: %s\n", strings.Join(prop.Scope, scopeListSep))
	if len(prop.Blocked) > 0 {
		a.printf(a.env.Stdout, "no free prefix for: %s\n", strings.Join(prop.Blocked, scopeListSep))
	}
	return ExitOK
}
