package task_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

func TestStartCreatesTask(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	gitignoreBefore, err := os.ReadFile(filepath.Join(f.Dir, ".gitignore"))
	require.NoError(t, err)
	baseTip := f.Run("rev-parse", "main")

	got, err := task.Start(context.Background(), f.Deps, f.Dir,
		task.StartInput{ID: "alpha", Owner: "tester", Scope: []string{"pkg/a/", "./docs/x.md"}})
	require.NoError(t, err)

	wt := filepath.Join(f.Dir, ".worktrees", "alpha")
	t.Run("good record fields", func(t *testing.T) {
		assert.Equal(t, "alpha", got.ID)
		assert.Equal(t, "agent/alpha", got.Branch)
		assert.Equal(t, baseTip, got.BaseSHA)
		assert.Equal(t, "tester", got.Owner)
		assert.Equal(t, wt, got.Worktree)
		assert.Equal(t, registry.StateActive, got.State)
		assert.Equal(t, []string{"pkg/a", "docs/x.md"}, got.Scope)
		assert.Equal(t, got, f.get(t, "alpha"))
	})
	t.Run("good worktree on task branch", func(t *testing.T) {
		assert.Equal(t, "agent/alpha", f.RunIn(wt, "symbolic-ref", "--short", "HEAD"))
		assert.Equal(t, baseTip, f.RunIn(wt, "rev-parse", "HEAD"))
	})
	t.Run("good journal started", func(t *testing.T) {
		entries := f.entries(t)
		require.Len(t, entries, 1)
		assert.Equal(t, task.EventStarted, entries[0].Event)
		assert.Equal(t, "alpha", entries[0].Task)
		assert.Equal(t, baseTip, entries[0].Fields[task.FieldBaseSHA])
		assert.Equal(t, "pkg/a,docs/x.md", entries[0].Fields[task.FieldScope])
	})
	t.Run("good worktrees ignored through info/exclude only", func(t *testing.T) {
		assert.Empty(t, f.Run("status", "--porcelain"))
		assert.Equal(t, ".worktrees/x", f.Run("check-ignore", ".worktrees/x"))
		exclude, err := os.ReadFile(filepath.Join(f.Common, "info", "exclude"))
		require.NoError(t, err)
		assert.Contains(t, string(exclude), "/.worktrees/\n")
		gitignoreAfter, err := os.ReadFile(filepath.Join(f.Dir, ".gitignore"))
		require.NoError(t, err)
		assert.Equal(t, gitignoreBefore, gitignoreAfter)
	})
	t.Run("edge second start does not repeat the exclude entry", func(t *testing.T) {
		f.start(t, "beta", "pkg/b")
		exclude, err := os.ReadFile(filepath.Join(f.Common, "info", "exclude"))
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(string(exclude), "/.worktrees/\n"))
	})
	t.Run("edge start from inside another task worktree", func(t *testing.T) {
		g, err := task.Start(context.Background(), f.Deps, wt, task.StartInput{ID: "gamma", Scope: []string{"pkg/g"}})
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(f.Dir, ".worktrees", "gamma"), g.Worktree)
	})
}

func TestStartExcludeFileEdges(t *testing.T) {
	t.Parallel()
	t.Run("edge existing exclude without trailing newline", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		path := filepath.Join(f.Common, "info", "exclude")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), dirMode))
		require.NoError(t, os.WriteFile(path, []byte("*.swp"), fileMode))
		f.start(t, "a", "pkg/a")
		assert.Equal(t, "*.swp\n/.worktrees/\n", readFile(t, path))
	})
	t.Run("edge already ignored by the tracked gitignore leaves exclude alone", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		f.Write(".gitignore", "/.worktrees/\n")
		f.Commit("ignore worktrees", ".gitignore")
		f.start(t, "a", "pkg/a")
		exclude, err := os.ReadFile(filepath.Join(f.Common, "info", "exclude"))
		require.NoError(t, err)
		assert.NotContains(t, string(exclude), ".worktrees")
	})
}

func TestStartScopeClash(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		held      string
		want      string
		wantClash bool
	}{
		{name: "bad wanted file under held dir", held: "pkg/a", want: "pkg/a/x.go", wantClash: true},
		{name: "bad wanted dir over held file", held: "pkg/a/x.go", want: "pkg/a", wantClash: true},
		{name: "bad identical prefix", held: "pkg/a", want: "pkg/a", wantClash: true},
		{name: "bad whole repository", held: "pkg/a", want: ".", wantClash: true},
		{name: "good sibling with common name prefix", held: "pkg/a", want: "pkg/ab", wantClash: false},
		{name: "good disjoint", held: "pkg/a", want: "cmd", wantClash: false},
		{name: "good shared path under held dir", held: "go.mod", want: "go.mod", wantClash: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			f.start(t, "holder", tt.held)

			_, err := task.Start(context.Background(), f.Deps, f.Dir, task.StartInput{ID: "second", Scope: []string{tt.want}})
			if !tt.wantClash {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, task.ErrScopeClash)
			assert.Contains(t, err.Error(), `"holder"`)
			assert.Contains(t, err.Error(), `"`+tt.held+`"`)
			assert.Contains(t, err.Error(), `"`+tt.want+`"`)
			assert.False(t, exists(filepath.Join(f.Dir, ".worktrees", "second")), "no worktree")
			_, branchErr := f.Git.Run(context.Background(), f.Dir, "rev-parse", "--verify", "--quiet", "refs/heads/agent/second")
			assert.Equal(t, 1, gitx.ExitCode(branchErr), "no branch")
			_, getErr := f.Reg.Get("second")
			assert.ErrorIs(t, getErr, registry.ErrNotFound, "no record")
			assert.Len(t, f.entries(t), 1, "only the holder is journaled")
		})
	}
	t.Run("edge shared path claimed by two tasks", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		f.start(t, "one", "pkg/a", "go.mod")
		f.start(t, "two", "pkg/b", "go.mod")
	})
	t.Run("good scope released after abandon", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		f.start(t, "one", "pkg/a")
		_, err := task.Abandon(context.Background(), f.Deps, f.Dir, "one")
		require.NoError(t, err)
		f.start(t, "two", "pkg/a")
	})
	t.Run("good scope released after landed", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		one := f.start(t, "one", "pkg/a")
		one.State = registry.StateLanded
		f.put(t, one)
		f.start(t, "two", "pkg/a")
	})
}

func TestStartInvalidInput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		wantErr error
		in      task.StartInput
	}{
		{name: "bad empty id", in: task.StartInput{Scope: []string{"pkg"}}, wantErr: registry.ErrInvalidID},
		{name: "bad uppercase id", in: task.StartInput{ID: "Bad", Scope: []string{"pkg"}}, wantErr: registry.ErrInvalidID},
		{name: "bad traversal id", in: task.StartInput{ID: "../x", Scope: []string{"pkg"}}, wantErr: registry.ErrInvalidID},
		{name: "bad empty scope", in: task.StartInput{ID: "a"}},
		{name: "bad empty prefix", in: task.StartInput{ID: "a", Scope: []string{""}}, wantErr: scope.ErrInvalidPath},
		{name: "bad absolute prefix", in: task.StartInput{ID: "a", Scope: []string{"/etc"}}, wantErr: scope.ErrInvalidPath},
		{name: "bad escaping prefix", in: task.StartInput{ID: "a", Scope: []string{"../x"}}, wantErr: scope.ErrInvalidPath},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			_, err := task.Start(context.Background(), f.Deps, f.Dir, tt.in)
			require.Error(t, err)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
			}
			assert.False(t, exists(filepath.Join(f.Dir, ".worktrees")))
		})
	}
}

func TestStartNotEnabled(t *testing.T) {
	t.Parallel()
	t.Run("bad no config file", func(t *testing.T) {
		t.Parallel()
		f := newPlain(t)
		_, err := task.Start(context.Background(), f.Deps, f.Dir, task.StartInput{ID: "a", Scope: []string{"pkg"}})
		require.ErrorIs(t, err, config.ErrNotEnabled)
		assert.False(t, exists(filepath.Join(f.Dir, ".worktrees")))
	})
	t.Run("bad config present only in the work tree, not on the base branch", func(t *testing.T) {
		t.Parallel()
		f := newPlain(t)
		f.Write(".collab.yaml", "")
		_, err := task.Start(context.Background(), f.Deps, f.Dir, task.StartInput{ID: "a", Scope: []string{"pkg"}})
		require.ErrorIs(t, err, config.ErrNotEnabled)
	})
	t.Run("bad not a repository", func(t *testing.T) {
		t.Parallel()
		f := newPlain(t)
		_, err := task.Start(context.Background(), f.Deps, t.TempDir(), task.StartInput{ID: "a", Scope: []string{"pkg"}})
		require.ErrorIs(t, err, gitx.ErrNotRepo)
	})
}

func TestStartExists(t *testing.T) {
	t.Parallel()
	start := func(f *fixture) error {
		_, err := task.Start(context.Background(), f.Deps, f.Dir, task.StartInput{ID: "a", Scope: []string{"pkg/a"}})
		return err
	}
	t.Run("bad second start of the same id", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		f.start(t, "a", "pkg/a")
		require.ErrorIs(t, start(f), task.ErrExists)
		assert.Len(t, f.entries(t), 1)
	})
	t.Run("bad branch already exists", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		f.Run("branch", "agent/a")
		require.ErrorIs(t, start(f), task.ErrExists)
		assert.False(t, exists(filepath.Join(f.Dir, ".worktrees", "a")))
		_, err := f.Reg.Get("a")
		assert.ErrorIs(t, err, registry.ErrNotFound)
	})
	t.Run("bad path already exists", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		require.NoError(t, os.MkdirAll(filepath.Join(f.Dir, ".worktrees", "a"), dirMode))
		require.ErrorIs(t, start(f), task.ErrExists)
		_, err := f.Reg.Get("a")
		assert.ErrorIs(t, err, registry.ErrNotFound)
		_, branchErr := f.Git.Run(context.Background(), f.Dir, "rev-parse", "--verify", "--quiet", "refs/heads/agent/a")
		assert.Equal(t, 1, gitx.ExitCode(branchErr), "no branch")
	})
	t.Run("bad abandoned task keeps its branch", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		f.start(t, "a", "pkg/a")
		_, err := task.Abandon(context.Background(), f.Deps, f.Dir, "a")
		require.NoError(t, err)
		require.ErrorIs(t, start(f), task.ErrExists)
	})
}

func TestStartBareLayout(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	bare := filepath.Join(parent, "proj.git")
	f.RunIn(parent, "clone", "--bare", f.Dir, bare)
	reg := registry.NewFS(bare)
	deps := task.Deps{Git: f.Git, Reg: reg}

	got, err := task.Start(context.Background(), deps, bare, task.StartInput{ID: "a", Scope: []string{"pkg/a"}})
	require.NoError(t, err)

	wt := filepath.Join(bare, "trees", "a")
	assert.Equal(t, wt, got.Worktree)
	assert.Equal(t, "agent/a", f.RunIn(wt, "symbolic-ref", "--short", "HEAD"))
	assert.NotContains(t, readFile(t, filepath.Join(bare, "info", "exclude")), ".worktrees")
	assert.Equal(t, f.Run("rev-parse", "main"), got.BaseSHA)
}

func TestStartConcurrentClash(t *testing.T) {
	t.Parallel()
	const rounds = 20
	for i := range rounds {
		t.Run("round "+string(rune('a'+i)), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			scopes := map[string]string{"left": "pkg/x", "right": "pkg/x/y"}
			errs := make(map[string]error, len(scopes))
			var mu sync.Mutex
			var wg sync.WaitGroup
			for id, sc := range scopes {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := task.Start(context.Background(), f.Deps, f.Dir, task.StartInput{ID: id, Scope: []string{sc}})
					mu.Lock()
					errs[id] = err
					mu.Unlock()
				}()
			}
			wg.Wait()

			var ok, clashed int
			for _, err := range errs {
				if err == nil {
					ok++
					continue
				}
				require.ErrorIs(t, err, task.ErrScopeClash)
				clashed++
			}
			assert.Equal(t, 1, ok, "exactly one start wins")
			assert.Equal(t, 1, clashed)
			tasks, err := f.Reg.List()
			require.NoError(t, err)
			assert.Len(t, tasks, 1)
		})
	}
}

func TestStartFailedJournalFreesTheScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	journal := filepath.Join(f.Common, "collab", "journal.jsonl")
	require.NoError(t, os.MkdirAll(journal, dirMode))

	_, err := task.Start(context.Background(), f.Deps, f.Dir, task.StartInput{ID: "a", Owner: "tester", Scope: []string{"pkg/a"}})
	require.ErrorContains(t, err, "journal")
	require.NoError(t, os.Remove(journal))

	assert.Equal(t, registry.StateAbandoned, f.get(t, "a").State)
	f.start(t, "b", "pkg/a")
}
