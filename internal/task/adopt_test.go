package task_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const emptyTreeType = "tree"

// outsideBranch creates branch name from rev with one commit of files, using plain git in a scratch worktree.
func (f *fixture) outsideBranch(t *testing.T, name, rev string, files map[string]string) string {
	t.Helper()
	scratch := t.TempDir() + "/scratch"
	f.Run("worktree", "add", "-b", name, scratch, rev)
	sha := f.commitIn(t, scratch, name+" work", files)
	f.Run("worktree", "remove", "--force", scratch)
	return sha
}

func (f *fixture) adopt(id, ref string, scope ...string) (registry.Task, error) {
	return task.Adopt(context.Background(), f.Deps, f.Dir, task.AdoptInput{ID: id, Ref: ref, Owner: "tester", Scope: scope})
}

func TestAdoptCreatesTask(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	mergeBase := f.Run("rev-parse", "main")
	tip := f.outsideBranch(t, "legacy", "main", map[string]string{"pkg/a/x.txt": "x\n", "go.mod": "module m\n"})
	f.commitIn(t, f.Dir, "base moves on", map[string]string{"other/y.txt": "y\n"})

	got, err := f.adopt("alpha", "legacy", "pkg/a/")
	require.NoError(t, err)

	wt := f.Dir + "/.worktrees/alpha"
	assert.Equal(t, "alpha", got.ID)
	assert.Equal(t, "agent/alpha", got.Branch)
	assert.Equal(t, "main", got.Base)
	assert.Equal(t, mergeBase, got.BaseSHA)
	assert.Equal(t, "tester", got.Owner)
	assert.Equal(t, wt, got.Worktree)
	assert.Equal(t, registry.StateActive, got.State)
	assert.Equal(t, []string{"pkg/a"}, got.Scope)
	assert.Equal(t, got, f.get(t, "alpha"))
	assert.Equal(t, tip, f.RunIn(wt, "rev-parse", "HEAD"))
	assert.Equal(t, "agent/alpha", f.RunIn(wt, "symbolic-ref", "--short", "HEAD"))
	assert.Equal(t, tip, f.Run("rev-parse", "legacy"), "the source branch stays where it was")
	assert.Equal(t, ".worktrees/x", f.Run("check-ignore", ".worktrees/x"))

	entries := f.entries(t)
	require.Len(t, entries, 1)
	assert.Equal(t, task.EventAdopted, entries[0].Event)
	assert.Equal(t, "alpha", entries[0].Task)
	assert.Equal(t, map[string]string{
		task.FieldRef: "legacy", task.FieldSHA: tip, task.FieldBaseSHA: mergeBase, task.FieldScope: "pkg/a",
	}, entries[0].Fields)
}

func TestAdoptRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		setup   func(t *testing.T, f *fixture)
		id, ref string
		scope   []string
		wantErr error
		wantMsg []string
		// holdsID marks a case where a pre-existing task or branch owns the id.
		holdsID bool
	}{
		{
			name: "bad scope clash names the holder",
			setup: func(t *testing.T, f *fixture) {
				f.start(t, "holder", "pkg/a")
				f.outsideBranch(t, "legacy", "main", map[string]string{"pkg/a/x.txt": "x\n"})
			},
			id: "alpha", ref: "legacy", scope: []string{"pkg/a/sub"},
			wantErr: task.ErrScopeClash, wantMsg: []string{`task "holder"`},
		},
		{
			name: "bad live task with the same id",
			setup: func(t *testing.T, f *fixture) {
				f.start(t, "alpha", "pkg/z")
				f.outsideBranch(t, "legacy", "main", map[string]string{"pkg/a/x.txt": "x\n"})
			},
			id: "alpha", ref: "legacy", scope: []string{"pkg/a"},
			wantErr: task.ErrExists, holdsID: true,
		},
		{
			name: "bad branch agent/id exists",
			setup: func(t *testing.T, f *fixture) {
				f.outsideBranch(t, "legacy", "main", map[string]string{"pkg/a/x.txt": "x\n"})
				f.Run("branch", "agent/alpha", "main")
			},
			id: "alpha", ref: "legacy", scope: []string{"pkg/a"},
			wantErr: task.ErrExists, wantMsg: []string{"agent/alpha"}, holdsID: true,
		},
		{
			name: "bad paths outside the scope are listed",
			setup: func(t *testing.T, f *fixture) {
				f.outsideBranch(t, "legacy", "main", map[string]string{
					"pkg/a/x.txt": "x\n", "docs/one.md": "1\n", "docs/two.md": "2\n",
				})
			},
			id: "alpha", ref: "legacy", scope: []string{"pkg/a"},
			wantErr: task.ErrOutOfScope, wantMsg: []string{"docs/one.md", "docs/two.md"},
		},
		{
			name:  "bad unknown ref",
			setup: func(*testing.T, *fixture) {},
			id:    "alpha", ref: "nope", scope: []string{"pkg/a"},
			wantErr: task.ErrBadRef,
		},
		{
			name:  "bad ref that looks like an option",
			setup: func(*testing.T, *fixture) {},
			id:    "alpha", ref: "--all", scope: []string{"pkg/a"},
			wantErr: task.ErrBadRef,
		},
		{
			name: "bad ref already merged",
			setup: func(t *testing.T, f *fixture) {
				f.Run("branch", "old", "main")
				f.commitIn(t, f.Dir, "base moves on", map[string]string{"other/y.txt": "y\n"})
			},
			id: "alpha", ref: "old", scope: []string{"pkg/a"},
			wantErr: task.ErrNothingToLand,
		},
		{
			name: "bad ref equal to the base tip",
			setup: func(*testing.T, *fixture) {
			},
			id: "alpha", ref: "main", scope: []string{"pkg/a"},
			wantErr: task.ErrNothingToLand,
		},
		{
			name: "bad no merge base",
			setup: func(t *testing.T, f *fixture) {
				tree := f.Run("hash-object", "-w", "-t", emptyTreeType, "/dev/null")
				root := f.Run("commit-tree", "-m", "unrelated", tree)
				f.Run("branch", "orphan", root)
			},
			id: "alpha", ref: "orphan", scope: []string{"pkg/a"},
			wantErr: task.ErrNoMergeBase,
		},
		{
			name: "bad empty scope",
			setup: func(t *testing.T, f *fixture) {
				f.outsideBranch(t, "legacy", "main", map[string]string{"pkg/a/x": "x\n"})
			},
			id: "alpha", ref: "legacy",
			wantErr: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			tt.setup(t, f)
			before := f.entries(t)

			_, err := f.adopt(tt.id, tt.ref, tt.scope...)

			require.Error(t, err)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			}
			for _, m := range tt.wantMsg {
				assert.Contains(t, err.Error(), m)
			}
			assert.Equal(t, before, f.entries(t), "a refused adopt journals nothing")
			if !tt.holdsID {
				assert.NoDirExists(t, f.Dir+"/.worktrees/"+tt.id)
				assert.Empty(t, f.Run("branch", "--list", "agent/"+tt.id))
			}
		})
	}
}

func TestAdoptAllowsSharedAndGeneratedPaths(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.outsideBranch(t, "legacy", "main", map[string]string{
		"pkg/a/x.txt": "x\n", "go.mod": "module m\n", "gen/out.txt": "g\n",
	})

	_, err := f.adopt("alpha", "legacy", "pkg/a")

	require.NoError(t, err)
}

func TestAdoptSharedPathExemptFromClash(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "holder", "go.mod")
	f.outsideBranch(t, "legacy", "main", map[string]string{"pkg/a/x.txt": "x\n", "go.mod": "module m\n"})

	_, err := f.adopt("alpha", "legacy", "pkg/a", "go.mod")

	require.NoError(t, err)
}

func TestAdoptSecondTaskOnSameScopeIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.outsideBranch(t, "legacy", "main", map[string]string{"pkg/a/x.txt": "x\n"})

	_, err := f.adopt("alpha", "legacy", "pkg/a")
	require.NoError(t, err)
	_, err = f.adopt("beta", "legacy", "pkg/a")

	require.ErrorIs(t, err, task.ErrScopeClash)
	assert.Empty(t, f.Run("branch", "--list", "agent/beta"))
}

// afterFetch runs run once, just after git fetched.
type afterFetch struct {
	gitx.Runner
	run func()
}

func (a afterFetch) Run(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := a.Runner.Run(ctx, dir, args...)
	if err == nil && len(args) > 0 && args[0] == "fetch" {
		a.run()
	}
	return out, err
}

func TestAdoptFetchIgnoresALaterFetch(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	want := f.outsideBranch(t, "wanted", "main", map[string]string{"pkg/a/x.txt": "x\n"})
	f.outsideBranch(t, "decoy", "main", map[string]string{"pkg/a/y.txt": "y\n"})
	f.Run("remote", "add", "origin", f.Dir)
	f.Deps.Git = afterFetch{Runner: f.Git, run: func() { f.Run("fetch", "--quiet", "origin", "refs/heads/decoy") }}

	got, err := task.Adopt(context.Background(), f.Deps, f.Dir,
		task.AdoptInput{ID: "a", Ref: "wanted", Remote: "origin", Owner: "tester", Scope: []string{"pkg/a"}})
	require.NoError(t, err)

	assert.Equal(t, want, f.RunIn(got.Worktree, "rev-parse", "HEAD"))
	assert.Empty(t, f.Run("for-each-ref", "refs/collab"))
}

func TestAdoptInterruptedFetchLeavesNoRef(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.outsideBranch(t, "wanted", "main", map[string]string{"pkg/a/x.txt": "x\n"})
	f.Run("remote", "add", "origin", f.Dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.Deps.Git = interruptedFetch{Runner: f.Git, cancel: cancel}

	_, err := task.Adopt(ctx, f.Deps, f.Dir,
		task.AdoptInput{ID: "a", Ref: "wanted", Remote: "origin", Owner: "tester", Scope: []string{"pkg/a"}})

	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, f.Run("for-each-ref", "refs/collab"))
}

// interruptedFetch cancels the command after git fetch wrote its ref.
type interruptedFetch struct {
	gitx.Runner
	cancel context.CancelFunc
}

func (i interruptedFetch) Run(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := i.Runner.Run(ctx, dir, args...)
	if err == nil && len(args) > 0 && args[0] == "fetch" {
		i.cancel()
		return "", context.Canceled
	}
	return out, err
}
