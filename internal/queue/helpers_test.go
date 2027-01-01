package queue_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const (
	baseBranch = "main"
	dirMode    = 0o750
	fileMode   = 0o600
)

type clock struct{ n atomic.Int64 }

func (c *clock) Now() time.Time {
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(c.n.Add(1)) * time.Second)
}

// env is one fixture clone, either a normal checkout or a bare repository.
type env struct {
	t      *testing.T
	repo   *testrepo.Repo
	reg    *registry.FS
	clock  *clock
	dir    string // path handed to queue.Land
	common string
	trees  string // parent of the task worktrees
	opts   queue.Options
	bare   bool
}

// newEnv creates a repository on main; cfg is committed as .collab.yaml unless empty.
func newEnv(t *testing.T, cfg string, files map[string]string) *env {
	t.Helper()
	repo := testrepo.New(t)
	var paths []string
	if cfg != "" {
		repo.Write(".collab.yaml", cfg)
		paths = append(paths, ".collab.yaml")
	}
	for p, c := range files {
		repo.Write(p, c)
		paths = append(paths, p)
	}
	if len(paths) > 0 {
		repo.Commit("seed", paths...)
	}
	return newEnvFrom(t, repo, repo.Dir, filepath.Join(repo.Dir, ".git"), filepath.Join(repo.Dir, ".worktrees"), false)
}

// newBareEnv clones the seeded repository bare; no checkout has main.
func newBareEnv(t *testing.T, cfg string, files map[string]string) *env {
	t.Helper()
	src := newEnv(t, cfg, files)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	bare := filepath.Join(parent, "repo.git")
	src.repo.Run("clone", "--bare", src.repo.Dir, bare)
	return newEnvFrom(t, src.repo, bare, bare, filepath.Join(parent, "trees"), true)
}

func newEnvFrom(t *testing.T, repo *testrepo.Repo, dir, common, trees string, bare bool) *env {
	t.Helper()
	clk := &clock{}
	reg := registry.NewFS(common)
	reg.Now = clk.Now
	return &env{
		t: t, repo: repo, reg: reg, clock: clk, dir: dir, common: common, trees: trees, bare: bare,
		opts: queue.Options{Git: repo.Git, Sh: cmdx.Sh{Env: repo.Env}, Reg: testrepo.Patient{FS: reg}},
	}
}

func (e *env) git(dir string, args ...string) string {
	e.t.Helper()
	return e.repo.RunIn(dir, args...)
}

func (e *env) tryGit(dir string, args ...string) (string, error) {
	e.t.Helper()
	return e.repo.Git.Run(context.Background(), dir, args...)
}

func (e *env) land(ctx context.Context) ([]queue.Outcome, error) {
	e.t.Helper()
	return queue.Land(ctx, e.dir, e.opts)
}

func (e *env) mustLand() []queue.Outcome {
	e.t.Helper()
	out, err := e.land(context.Background())
	require.NoError(e.t, err)
	return out
}

func (e *env) baseSHA() string {
	e.t.Helper()
	return e.git(e.common, "rev-parse", "refs/heads/"+baseBranch)
}

func (e *env) worktreePath(id string) string { return filepath.Join(e.trees, id) }

func (e *env) landDir(id string) string { return filepath.Join(queue.LandRoot(e.common), id) }

// addTask creates the worktree and branch the way collab start does, commits one commit per
// file set, and registers the task as queued.
func (e *env) addTask(id string, commits ...map[string]string) registry.Task {
	e.t.Helper()
	wt := e.worktreePath(id)
	baseSHA := e.baseSHA()
	e.git(e.common, "worktree", "add", "-b", registry.BranchFor(id), wt, baseBranch)
	for i, files := range commits {
		e.commitIn(wt, id+" commit "+string(rune('a'+i)), files)
	}
	task := registry.Task{
		ID: id, Branch: registry.BranchFor(id), Base: baseBranch, BaseSHA: baseSHA, Worktree: wt,
		State: registry.StateQueued, SubmittedSHA: e.git(wt, "rev-parse", "HEAD"),
		QueuedAt: e.clock.Now(), Scope: []string{"."},
	}
	require.NoError(e.t, e.reg.Put(task))
	return task
}

func (e *env) commitIn(dir, msg string, files map[string]string) {
	e.t.Helper()
	args := []string{"add", "--"}
	for p, c := range files {
		full := filepath.Join(dir, p)
		require.NoError(e.t, os.MkdirAll(filepath.Dir(full), dirMode))
		require.NoError(e.t, os.WriteFile(full, []byte(c), fileMode))
		args = append(args, p)
	}
	e.git(dir, args...)
	e.git(dir, "commit", "-m", msg)
}

func (e *env) commitOnMain(msg string, files map[string]string) string {
	e.t.Helper()
	e.commitIn(e.repo.Dir, msg, files)
	return e.git(e.repo.Dir, "rev-parse", "HEAD")
}

func (e *env) queueAt(id string, at time.Time) {
	e.t.Helper()
	task, err := e.reg.Get(id)
	require.NoError(e.t, err)
	task.QueuedAt = at
	require.NoError(e.t, e.reg.Put(task))
}

func (e *env) task(id string) registry.Task {
	e.t.Helper()
	task, err := e.reg.Get(id)
	require.NoError(e.t, err)
	return task
}

func (e *env) events(name string) []registry.Entry {
	e.t.Helper()
	all, err := e.reg.Entries()
	require.NoError(e.t, err)
	var out []registry.Entry
	for _, en := range all {
		if en.Event == name {
			out = append(out, en)
		}
	}
	return out
}

func (e *env) branchExists(id string) bool {
	e.t.Helper()
	_, err := e.tryGit(e.common, "show-ref", "--verify", "--quiet", "refs/heads/"+registry.BranchFor(id))
	return err == nil
}

func (e *env) requireLinearHistory() {
	e.t.Helper()
	merges := e.git(e.common, "rev-list", "--min-parents=2", "refs/heads/"+baseBranch)
	require.Empty(e.t, merges, "base history has merge commits")
}

func (e *env) subjects() []string {
	e.t.Helper()
	return strings.Split(e.git(e.common, "log", "--format=%s", "--reverse", "refs/heads/"+baseBranch), "\n")
}

func (e *env) requireNoLandDirs() {
	e.t.Helper()
	entries, err := os.ReadDir(queue.LandRoot(e.common))
	if os.IsNotExist(err) {
		return
	}
	require.NoError(e.t, err)
	require.Empty(e.t, entries, "land worktree dirs left behind")
	list := e.git(e.common, "worktree", "list", "--porcelain")
	require.NotContains(e.t, list, filepath.Join(queue.LandRoot(e.common), ""), "land worktree still registered")
}

func (e *env) requireGitClean() {
	e.t.Helper()
	require.Empty(e.t, e.git(e.repo.Dir, "status", "--porcelain", "--untracked-files=no"))
}

// fakeCheck is a check.Check that returns canned results and records its inputs.
type fakeCheck struct {
	err      error
	run      func()
	name     string
	findings []check.Finding
	seen     []check.Input
}

func (f *fakeCheck) Name() string { return f.name }

func (f *fakeCheck) Run(_ context.Context, in check.Input) ([]check.Finding, error) {
	f.seen = append(f.seen, in)
	if f.run != nil {
		f.run()
	}
	return f.findings, f.err
}

var _ gitx.Runner = gitx.Exec{}

// hookGit runs before on every git call, then delegates to the real runner.
type hookGit struct {
	gitx.Runner
	before func(dir string, args []string)
}

func (h hookGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if h.before != nil {
		h.before(dir, args)
	}
	return h.Runner.Run(ctx, dir, args...)
}

// failFor is a check that errors for one task and passes for the others.
type failFor struct {
	err error
	id  string
}

func (f failFor) Name() string { return "flaky" }

func (f failFor) Run(_ context.Context, in check.Input) ([]check.Finding, error) {
	if in.Task.ID == f.id {
		return nil, f.err
	}
	return nil, nil
}

// setTask rewrites the registry record of id.
func (e *env) setTask(id string, mutate func(*registry.Task)) {
	e.t.Helper()
	task := e.task(id)
	mutate(&task)
	require.NoError(e.t, e.reg.Put(task))
}
