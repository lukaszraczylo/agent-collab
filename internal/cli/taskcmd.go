package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	envOwner      = "COLLAB_OWNER"
	envUser       = "USER"
	supersedeSep  = ":"
	maxPositional = 1

	allowProtectedUsage = "approve changes to protected paths (config protect: and .collab.yaml); coordinator only"
	gateUsage           = "extra gate from the config extra_gates that the task must pass (repeatable)"
	staleGateNote       = "gate result is stale: run collab verify (or your gate) before collab submit"
)

func (a *app) taskDeps(commonDir string) task.Deps {
	return task.Deps{Git: a.env.Git, Reg: a.registry(commonDir), Now: a.env.Now, CommonDir: commonDir}
}

// commonDir locates the git common dir of the working directory.
func (a *app) commonDir(ctx context.Context) (string, error) {
	repo, err := gitx.Discover(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return "", fmt.Errorf("locate repository: %w", err)
	}
	return repo.CommonDir, nil
}

func (a *app) owner(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if o := a.env.Getenv(envOwner); o != "" {
		return o
	}
	return a.env.Getenv(envUser)
}

// startOwner is owner for a new task, where the calling session comes before $USER. socket is
// set when that session is the owner, so the task stays its own after /clear renames it.
func (a *app) startOwner(commonDir, flagValue string) (name, socket string) {
	name = a.owner(flagValue)
	if a.env.Getenv(messagingSocketEnv) == "" {
		return name, ""
	}
	live, err := peers.NewStore(commonDir).Live()
	if err != nil {
		a.warn(err)
		return name, ""
	}
	self, err := a.ownRecord(live)
	if err != nil {
		return name, ""
	}
	if flagValue == "" && a.env.Getenv(envOwner) == "" {
		name = self.Label
	}
	if name != self.Label {
		return name, ""
	}
	return name, self.Socket
}

func (a *app) startCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("start")
	var scopes stringList
	fs.Var(&scopes, "scope", "path prefix the task claims (repeatable)")
	owner := fs.String("owner", "", "task owner; default $COLLAB_OWNER, then the label of this session, then $USER")
	allow := fs.Bool("allow-protected", false, allowProtectedUsage)
	var gates stringList
	fs.Var(&gates, "gate", gateUsage)
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) != 1 {
		return a.usageError("start needs exactly one task id")
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	name, socket := a.startOwner(commonDir, *owner)
	t, err := task.Start(ctx, a.taskDeps(commonDir), a.env.Dir, task.StartInput{
		ID: pos[0], Owner: name, Socket: socket, Scope: scopes, Gates: gates, AllowProtected: *allow,
	})
	if err != nil {
		return a.fail(err)
	}
	a.printf(a.env.Stdout, "%s\n", t.Worktree)
	a.printf(a.env.Stderr, "collab: started %s on %s from %s, scope %s\n",
		t.ID, t.Branch, short(t.BaseSHA), strings.Join(t.Scope, ", "))
	a.warnLooseScope(ctx, t.BaseSHA, t.Scope)
	return ExitOK
}

// warnLooseScope prints a warning for each prefix that looks like a file-name prefix. It never fails the command.
func (a *app) warnLooseScope(ctx context.Context, rev string, prefixes []string) {
	warnings, err := task.LooseScope(ctx, a.env.Git, a.env.Dir, rev, prefixes)
	if err != nil {
		a.printf(a.env.Stderr, "collab: warning: scope check skipped: %v\n", err)
		return
	}
	for _, w := range warnings {
		a.printf(a.env.Stderr, "collab: warning: %s\n", w)
	}
}

func (a *app) submitCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("submit")
	var supersedes stringList
	fs.Var(&supersedes, "supersedes", "<sha>:<path> of landed lines this task removes on purpose (repeatable)")
	reason := fs.String("reason", "", "why the lines go; required with --supersedes")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > maxPositional {
		return a.usageError("submit takes at most one task id")
	}
	sup, err := parseSupersedes(supersedes, *reason)
	if err != nil {
		return a.fail(err)
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	in := task.SubmitInput{Supersedes: sup}
	if len(pos) == 1 {
		in.ID = pos[0]
	}
	deps := a.taskDeps(commonDir)
	deps.Caller, deps.CallerSocket = a.callerSession(commonDir), a.env.Getenv(messagingSocketEnv)
	t, err := task.Submit(ctx, deps, a.env.Dir, in)
	if err != nil {
		return a.fail(err)
	}
	a.printf(a.env.Stdout, "%s: queued at %s\n", t.ID, short(t.SubmittedSHA))
	return ExitOK
}

func parseSupersedes(entries []string, reason string) ([]registry.Supersede, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(reason) == "" {
		return nil, fmt.Errorf("--reason is required with --supersedes")
	}
	out := make([]registry.Supersede, 0, len(entries))
	for _, e := range entries {
		sha, path, found := strings.Cut(e, supersedeSep)
		if !found || sha == "" || path == "" {
			return nil, fmt.Errorf("--supersedes %q must look like <sha>:<path>", e)
		}
		out = append(out, registry.Supersede{Commit: sha, Path: path, Reason: reason})
	}
	return out, nil
}

func (a *app) syncCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("sync")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > maxPositional {
		return a.usageError("sync takes at most one task id")
	}
	id := ""
	if len(pos) == 1 {
		id = pos[0]
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	deps := a.taskDeps(commonDir)
	deps.Caller, deps.CallerSocket = a.callerSession(commonDir), a.env.Getenv(messagingSocketEnv)
	res, err := task.Sync(ctx, deps, a.env.Dir, id)
	if err != nil {
		return a.fail(err)
	}
	if res.Rebased {
		a.printf(a.env.Stdout, "rebased onto the base branch\n%s\n", staleGateNote)
		return ExitOK
	}
	a.printConflicts(res.Conflicts)
	return ExitIncomplete
}

func (a *app) printConflicts(files []task.FileContext) {
	w := a.env.Stdout
	a.printf(w, "rebase stopped with conflicts in %d file(s)\n", len(files))
	for _, f := range files {
		a.printf(w, "\n%s\n  base commits since this task started:\n", f.Path)
		if len(f.Commits) == 0 {
			a.printf(w, "    (none found)\n")
		}
		for _, c := range f.Commits {
			who := ""
			if c.Task != "" {
				who = " (task " + c.Task + ")"
			}
			a.printf(w, "    %s %s%s\n", short(c.SHA), c.Subject, who)
		}
	}
	a.printf(w, "\nRead the base commits above and keep the intent of both sides in each file.\n"+
		"Edit each conflicted file, then run:\n  git add <file>\n  git rebase --continue\n"+
		"Never resolve a file by taking one side whole (no checkout --ours or --theirs).\n")
}

func (a *app) abandonCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("abandon")
	remove := fs.Bool("remove", false, "delete the task worktree and branch after abandoning")
	discard := fs.Bool("discard", false, "with --remove, drop uncommitted changes and unlanded commits")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) != 1 {
		return a.usageError("abandon needs exactly one task id")
	}
	if *discard && !*remove {
		return a.usageError("abandon --discard needs --remove")
	}
	commonDir, err := a.commonDir(ctx)
	if err != nil {
		return a.fail(err)
	}
	deps := a.taskDeps(commonDir)
	deps.Caller, deps.CallerSocket = a.callerSession(commonDir), a.env.Getenv(messagingSocketEnv)
	var withdrawn []task.Offer
	deps.Notify = func(o task.Offer, err error) {
		if err != nil {
			a.warn(fmt.Errorf("withdraw handoff: %w", err))
		}
		if o.Task != "" {
			withdrawn = append(withdrawn, o)
		}
	}
	// A failure after the abandon still leaves a receiver to stop.
	defer func() {
		for _, o := range withdrawn {
			a.printStopOrder(commonDir, o)
		}
	}()
	if *remove {
		code = a.abandonRemove(ctx, deps, pos[0], *discard)
	} else {
		code = a.abandonKeep(ctx, deps, pos[0])
	}
	if code == ExitOK {
		// An abandon can end the work of an idle spawned session, and no stop of it follows.
		if err := a.retireFinished(context.WithoutCancel(ctx), commonDir); err != nil {
			a.warn(fmt.Errorf("retire finished sessions: %w", err))
		}
	}
	return code
}

func (a *app) abandonKeep(ctx context.Context, deps task.Deps, id string) int {
	t, err := task.Abandon(ctx, deps, a.env.Dir, id)
	if err != nil {
		return a.fail(err)
	}
	a.printf(a.env.Stdout, "%s: abandoned; worktree %s and branch %s stay until you run collab doctor\n",
		t.ID, t.Worktree, t.Branch)
	return ExitOK
}

func (a *app) abandonRemove(ctx context.Context, deps task.Deps, id string, discard bool) int {
	t, rm, err := task.Remove(ctx, deps, a.env.Dir, id, discard)
	if err != nil {
		return a.fail(err)
	}
	a.printf(a.env.Stdout, "%s: abandoned\n", t.ID)
	if rm.Kept != "" {
		a.printf(a.env.Stdout, "  kept ignored files in %s\n", rm.Kept)
	}
	if rm.Worktree != "" {
		a.printf(a.env.Stdout, "  removed worktree %s\n", rm.Worktree)
	}
	if rm.Branch != "" {
		a.printf(a.env.Stdout, "  removed branch %s\n", rm.Branch)
	}
	return ExitOK
}
