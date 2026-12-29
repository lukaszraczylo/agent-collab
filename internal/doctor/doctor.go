// Package doctor reports leftovers of tasks, worktrees and branches. It removes nothing.
package doctor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/treelock"
)

// Finding kinds, in report order.
const (
	KindGitVersion         = "git-version"
	KindRegistryMissing    = "registry-missing"
	KindTaskUnreadable     = "task-unreadable"
	KindWorktreeMissing    = "worktree-missing"
	KindBranchMissing      = "branch-missing"
	KindBaseMissing        = "base-missing"
	KindOrphanBranch       = "orphan-branch"
	KindOrphanWorktree     = "orphan-worktree"
	KindLandingInterrupted = "landing-interrupted"
	KindUnjournalled       = "unjournalled-commit"
	KindHookInactive       = "hook-inactive"
	KindConfigWarning      = "config-warning"
	KindLandLeftover       = "land-leftover"
	KindRatchetLeftover    = "ratchet-leftover"
	KindRatchetCache       = "ratchet-cache"
	KindIdleTask           = "idle-task"
)

const (
	// MaxCacheFiles is the ratchet cache size above which doctor reports it.
	MaxCacheFiles = 50
	// IdleAfter is the age after which a live task without commits is reported.
	IdleAfter = 24 * time.Hour

	collabDir  = "collab"
	ratchetDir = "ratchet"
	// ratchetTreePrefix names the ratchet base trees under the landing root.
	ratchetTreePrefix = "_ratchet-"
	cacheDir          = "cache"
	headsPrefix       = "refs/heads/"
	agentPrefix       = "agent/"
	porcWorktree      = "worktree "
	porcBranch        = "branch "
	refSep            = "\n"
)

var kindOrder = []string{
	KindGitVersion, KindRegistryMissing, KindTaskUnreadable,
	KindWorktreeMissing, KindBranchMissing, KindBaseMissing, KindOrphanBranch, KindOrphanWorktree,
	KindLandingInterrupted, KindUnjournalled, KindHookInactive, KindConfigWarning,
	KindLandLeftover, KindRatchetLeftover, KindRatchetCache, KindIdleTask,
}

// Finding is one leftover. Subject names it: a task id, a branch, or a path.
type Finding struct {
	Kind, Subject, Detail string
}

// Option adjusts Inspect.
type Option func(*inspector)

// WithClock sets the clock that ages task records; the default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(i *inspector) { i.now = now }
}

// WithBase names the base branch that the opt-in and hook checks read when no live task pins one.
func WithBase(branch string) Option {
	return func(i *inspector) { i.base = branch }
}

type inspector struct {
	git      gitx.Runner
	reg      registry.Registry
	now      func() time.Time
	branches map[string]bool
	base     string
	repo     gitx.Repo
	findings []Finding
}

type worktree struct {
	path, branch string
}

// Inspect lists leftovers in the clone. The result is ordered by kind, then subject.
func Inspect(ctx context.Context, git gitx.Runner, reg registry.Registry, repo gitx.Repo, opts ...Option) ([]Finding, error) {
	i := &inspector{git: git, reg: reg, repo: repo, now: time.Now}
	for _, o := range opts {
		o(i)
	}
	tasks, unreadable, err := reg.Scan()
	if err != nil {
		return nil, fmt.Errorf("scan tasks: %w", err)
	}
	if err := i.checkGitVersion(ctx); err != nil {
		return nil, err
	}
	i.checkUnreadable(unreadable)
	if i.branches, err = i.agentBranches(ctx); err != nil {
		return nil, err
	}
	trees, err := i.worktrees(ctx)
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, t := range tasks {
		if t.State.Live() {
			live[branchOf(t)] = true
			if err := i.checkTask(ctx, t); err != nil {
				return nil, err
			}
		}
	}
	agentTrees := agentWorktrees(trees)
	if len(tasks) == 0 && len(unreadable) == 0 && (len(i.branches) > 0 || len(agentTrees) > 0) {
		i.addRegistryMissing(len(agentTrees))
	} else {
		i.addOrphans(agentTrees, live)
	}
	if err := i.checkJournal(ctx, tasks); err != nil {
		return nil, err
	}
	if err := i.checkDirs(); err != nil {
		return nil, err
	}
	slices.SortFunc(i.findings, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(slices.Index(kindOrder, a.Kind), slices.Index(kindOrder, b.Kind)),
			cmp.Compare(a.Subject, b.Subject),
		)
	})
	return i.findings, nil
}

func agentWorktrees(trees []worktree) []worktree {
	var out []worktree
	for _, w := range trees {
		if strings.HasPrefix(w.branch, agentPrefix) {
			out = append(out, w)
		}
	}
	return out
}

func (i *inspector) addOrphans(trees []worktree, live map[string]bool) {
	for b := range i.branches {
		if !live[b] {
			i.add(KindOrphanBranch, b, "agent branch has no live task")
		}
	}
	for _, w := range trees {
		if !live[w.branch] {
			i.add(KindOrphanWorktree, w.path, "worktree on "+w.branch+" has no live task")
		}
	}
}

func (i *inspector) add(kind, subject, detail string) {
	i.findings = append(i.findings, Finding{Kind: kind, Subject: subject, Detail: detail})
}

func branchOf(t registry.Task) string {
	if t.Branch != "" {
		return t.Branch
	}
	return registry.BranchFor(t.ID)
}

func (i *inspector) agentBranches(ctx context.Context) (map[string]bool, error) {
	out, err := i.git.Run(ctx, i.repo.CommonDir, "for-each-ref", "--format=%(refname)", headsPrefix+agentPrefix)
	if err != nil {
		return nil, fmt.Errorf("list agent branches: %w", err)
	}
	set := map[string]bool{}
	for ref := range strings.SplitSeq(out, refSep) {
		if ref != "" {
			set[strings.TrimPrefix(ref, headsPrefix)] = true
		}
	}
	return set, nil
}

func (i *inspector) worktrees(ctx context.Context) ([]worktree, error) {
	out, err := i.git.Run(ctx, i.repo.CommonDir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", err)
	}
	var trees []worktree
	for line := range strings.SplitSeq(out, refSep) {
		switch {
		case strings.HasPrefix(line, porcWorktree):
			trees = append(trees, worktree{path: strings.TrimPrefix(line, porcWorktree)})
		case strings.HasPrefix(line, porcBranch) && len(trees) > 0:
			trees[len(trees)-1].branch = strings.TrimPrefix(strings.TrimPrefix(line, porcBranch), headsPrefix)
		}
	}
	return trees, nil
}

func (i *inspector) checkTask(ctx context.Context, t registry.Task) error {
	if _, err := os.Stat(t.Worktree); t.Worktree == "" || errors.Is(err, fs.ErrNotExist) {
		i.add(KindWorktreeMissing, t.ID, "worktree directory "+t.Worktree+" does not exist")
	} else if err != nil {
		return fmt.Errorf("check worktree of %s: %w", t.ID, err)
	}
	branch := branchOf(t)
	if !i.branches[branch] {
		i.add(KindBranchMissing, t.ID, "branch "+branch+" does not exist")
		return nil
	}
	return i.checkIdle(ctx, t, branch)
}

func (i *inspector) checkIdle(ctx context.Context, t registry.Task, branch string) error {
	if t.Base == "" {
		i.add(KindBaseMissing, t.ID, "task records no base branch")
		return nil
	}
	if !i.baseExists(ctx, t.Base) {
		i.add(KindBaseMissing, t.ID, "base branch "+t.Base+" does not exist")
		return nil
	}
	if i.now().Sub(t.CreatedAt) <= IdleAfter {
		return nil
	}
	out, err := i.git.Run(ctx, i.repo.CommonDir, "rev-list", "--count", headsPrefix+t.Base+".."+headsPrefix+branch)
	if err != nil {
		return fmt.Errorf("count commits of %s: %w", t.ID, err)
	}
	n, err := strconv.Atoi(out)
	if err != nil {
		return fmt.Errorf("parse commit count of %s: %w", t.ID, err)
	}
	if n == 0 {
		i.add(KindIdleTask, t.ID, "no commits since "+t.CreatedAt.UTC().Format(time.RFC3339))
	}
	return nil
}

// baseExists treats any rev-parse failure as a missing ref; a real git fault resurfaces in the later calls.
func (i *inspector) baseExists(ctx context.Context, base string) bool {
	_, err := i.git.Run(ctx, i.repo.CommonDir, "rev-parse", "--verify", "--quiet", headsPrefix+base)
	return err == nil
}

func (i *inspector) checkDirs() error {
	root := filepath.Join(i.repo.CommonDir, collabDir)
	// The current landing root holds landing, verify and ratchet trees; the old roots hold what an older binary left.
	if err := i.leftovers(queue.LandRoot(i.repo.CommonDir), func(name string) (string, string) {
		if strings.HasPrefix(name, ratchetTreePrefix) {
			return KindRatchetLeftover, "left by a ratchet run"
		}
		return KindLandLeftover, "left by a landing"
	}); err != nil {
		return err
	}
	if err := i.leftovers(queue.LegacyLandRoot(i.repo.CommonDir), func(string) (string, string) {
		return KindLandLeftover, "left by a landing"
	}); err != nil {
		return err
	}
	ratchet := filepath.Join(root, ratchetDir)
	if err := i.leftovers(ratchet, func(name string) (string, string) {
		if name == cacheDir {
			return "", ""
		}
		return KindRatchetLeftover, "left by a ratchet run"
	}); err != nil {
		return err
	}
	return i.checkCache(filepath.Join(ratchet, cacheDir))
}

// leftovers reports each directory under dir that no live collab process holds; classify returns
// an empty kind for one to skip.
func (i *inspector) leftovers(dir string, classify func(name string) (kind, detail string)) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", dir, err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		kind, detail := classify(e.Name())
		if kind == "" {
			continue
		}
		p := filepath.Join(dir, e.Name())
		busy, err := treelock.Busy(p)
		if err != nil {
			return err
		}
		if !busy {
			i.add(kind, p, "directory "+detail)
		}
	}
	return nil
}

func (i *inspector) checkCache(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", dir, err)
	}
	var files int
	var size int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("stat %s: %w", e.Name(), err)
		}
		files++
		size += info.Size()
	}
	if files > MaxCacheFiles {
		i.add(KindRatchetCache, dir, fmt.Sprintf("%d files, %d bytes", files, size))
	}
	return nil
}

// Remedy returns the command an operator can run to clear f, or "" for an unknown kind.
// Doctor never runs it.
func Remedy(f Finding) string {
	q := shellQuote(f.Subject)
	switch f.Kind {
	case KindWorktreeMissing, KindBranchMissing, KindIdleTask:
		return "collab abandon " + f.Subject
	case KindBaseMissing:
		return "collab abandon " + f.Subject + ", or restore the base branch"
	case KindOrphanBranch:
		return "git branch -d " + q
	case KindOrphanWorktree:
		return "git worktree remove " + q
	case KindLandLeftover, KindRatchetLeftover:
		return "rm -rf " + q + " " + shellQuote(f.Subject+treelock.Suffix) + " && git worktree prune"
	case KindGitVersion:
		return "install git " + gitx.MinVersion().String() + " or later"
	case KindRegistryMissing:
		return "the registry under " + f.Subject + " is gone and the worktrees may hold unlanded work; " +
			"check each with `git -C <path> status` and `git log <base>..<branch>` before you remove anything"
	case KindTaskUnreadable:
		return "repair or remove " + q
	case KindLandingInterrupted:
		return "collab land"
	case KindUnjournalled:
		return "inspect with `git show " + f.Subject + "`; the commit skipped the landing checks"
	case KindHookInactive:
		return "see docs/hooks.md"
	case KindConfigWarning:
		return "fix or remove the key in " + config.FileName + " on the base branch"
	case KindRatchetCache:
		return "rm -rf " + q
	default:
		return ""
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
