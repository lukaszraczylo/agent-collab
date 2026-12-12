package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/green"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	branchRefPrefix = "refs/heads/"
	exitNotAncestor = 1 // git merge-base --is-ancestor: not an ancestor
	reuseOffNote    = "note: reuse_green is off; collab land will not use this record"
	notGreenLabel   = "not green"
	headRevision    = "HEAD"
)

var errNotSynced = errors.New("the base branch has commits that the task lacks; run collab sync first")

func (a *app) verifyCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("verify")
	ahead := fs.Bool("ahead", false, "verify against the head of the landing in progress instead of the base tip")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > maxPositional {
		return a.usageError("verify takes at most one task id")
	}
	repo, err := gitx.Discover(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return a.fail(fmt.Errorf("locate repository: %w", err))
	}
	id := ""
	if len(pos) == 1 {
		id = pos[0]
	}
	if id, err = a.resolveTaskID(ctx, repo, id); err != nil {
		return a.fail(err)
	}
	t, err := a.registry(repo.CommonDir).Get(id)
	if err != nil {
		return a.fail(fmt.Errorf("get task %s: %w", id, err))
	}
	if err := requireVerifiable(t); err != nil {
		return a.fail(err)
	}
	baseTip, cfg, err := a.baseConfig(ctx, repo.CommonDir, t)
	if err != nil {
		return a.fail(err)
	}
	opts := queue.VerifyOptions{
		Git: a.env.Git, Sh: a.env.Sh, Reg: a.registry(repo.CommonDir), Cfg: cfg, OnGate: a.printGateStart,
		Checks: a.landChecks(), Task: t, Dir: t.Worktree, CommonDir: repo.CommonDir, BaseTip: baseTip, Phase: green.PhaseVerify,
	}
	if *ahead {
		return a.verifyAhead(ctx, opts, cfg)
	}
	if err := a.requireSynced(ctx, t, baseTip); err != nil {
		return a.fail(err)
	}
	res, err := queue.Verify(ctx, opts)
	if err != nil {
		return a.fail(err)
	}
	return a.reportVerify(t.ID, res, cfg)
}

// resolveTaskID returns id, or the task of the branch checked out in the working directory.
// It follows the rule of task.Submit and task.Sync: a rebase in progress names the branch too.
func (a *app) resolveTaskID(ctx context.Context, repo gitx.Repo, id string) (string, error) {
	if id != "" {
		return id, registry.ValidID(id)
	}
	branch := repo.Branch
	if branch == "" {
		var err error
		if branch, err = task.RebaseBranch(ctx, a.env.Git, a.env.Dir); err != nil {
			return "", err
		}
	}
	inferred, ok := registry.IDFromBranch(branch)
	if !ok {
		return "", fmt.Errorf("%w: %q", task.ErrNotTaskBranch, branch)
	}
	return inferred, nil
}

func requireVerifiable(t registry.Task) error {
	switch {
	case t.Base == "":
		return fmt.Errorf("%w: task %q has no recorded base branch", task.ErrState, t.ID)
	case t.State == registry.StateLanded || t.State == registry.StateAbandoned:
		return fmt.Errorf("%w: task %q is %s", task.ErrState, t.ID, t.State)
	}
	return nil
}

// baseConfig returns the tip of the task's base branch and the config stored there, the one a landing reads.
func (a *app) baseConfig(ctx context.Context, commonDir string, t registry.Task) (string, *config.Config, error) {
	tip, err := a.env.Git.Run(ctx, commonDir, "rev-parse", "--verify", branchRefPrefix+t.Base)
	if err != nil {
		return "", nil, fmt.Errorf("resolve base %s: %w", t.Base, err)
	}
	cfg, err := config.LoadRef(ctx, a.env.Git, commonDir, tip)
	if err != nil {
		return "", nil, fmt.Errorf("load config from %s: %w", t.Base, err)
	}
	return tip, cfg, nil
}

// requireSynced refuses a dirty worktree, a rebase in progress, and a branch that lacks the base tip.
func (a *app) requireSynced(ctx context.Context, t registry.Task, baseTip string) error {
	branch, err := task.RebaseBranch(ctx, a.env.Git, t.Worktree)
	if err != nil {
		return err
	}
	if branch != "" {
		return fmt.Errorf("%w in %s", task.ErrRebaseInProgress, t.Worktree)
	}
	status, err := a.env.Git.Run(ctx, t.Worktree, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return fmt.Errorf("check %s is clean: %w", t.Worktree, err)
	}
	if status != "" {
		return fmt.Errorf("%w: %s", task.ErrDirty, strings.Join(strings.Split(status, "\n"), ", "))
	}
	_, err = a.env.Git.Run(ctx, t.Worktree, "merge-base", "--is-ancestor", baseTip, headRevision)
	if gitx.ExitCode(err) == exitNotAncestor {
		return errNotSynced
	}
	if err != nil {
		return fmt.Errorf("compare %s with the base tip: %w", t.Branch, err)
	}
	return nil
}

func (a *app) verifyAhead(ctx context.Context, opts queue.VerifyOptions, cfg *config.Config) int {
	res, err := queue.VerifyAhead(ctx, opts)
	if err != nil {
		return a.fail(err)
	}
	if res.Conflict {
		a.printf(a.env.Stdout, "%s: %s\n", opts.Task.ID, res.Detail)
		return ExitIncomplete
	}
	return a.reportVerify(opts.Task.ID, res.VerifyResult, cfg)
}

// reportVerify prints the outcome of a verify run and returns its exit code.
func (a *app) reportVerify(id string, res queue.VerifyResult, cfg *config.Config) int {
	if !res.Green {
		a.printf(a.env.Stdout, "%s: %s\n", id, notGreenLabel)
		for l := range strings.SplitSeq(strings.TrimRight(res.Detail, "\n"), "\n") {
			a.printf(a.env.Stdout, "%s%s\n", detailIndent, l)
		}
		return ExitIncomplete
	}
	a.printf(a.env.Stdout, errPrefix+"%s: green at %s on %s\n", id, short(res.Head), short(res.BaseTip))
	if cfg.ReuseGreen == config.ReuseOff {
		a.printf(a.env.Stderr, errPrefix+"%s\n", reuseOffNote)
	}
	return ExitOK
}
