package task_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/green"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

// readyTask starts task id with scope pkg/<id> and commits one in-scope file.
func readyTask(t *testing.T, f *fixture, id string) registry.Task {
	t.Helper()
	tk := f.start(t, id, "pkg/"+id)
	f.commitIn(t, tk.Worktree, "work", map[string]string{"pkg/" + id + "/x.go": "package x\n"})
	return tk
}

func submit(f *fixture, dir string, in task.SubmitInput) (registry.Task, error) {
	return task.Submit(context.Background(), f.Deps, dir, in)
}

func TestSubmitHappyPath(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := readyTask(t, f, "a")
	tk.State = registry.StateRejected
	tk.Detail = "guard said no"
	f.put(t, tk)

	got, err := submit(f, f.Dir, task.SubmitInput{ID: "a"})
	require.NoError(t, err)

	tip := f.RunIn(tk.Worktree, "rev-parse", "HEAD")
	assert.Equal(t, registry.StateQueued, got.State)
	assert.True(t, queuedAt.Equal(got.QueuedAt), "QueuedAt comes from Deps.Now")
	assert.Equal(t, tip, got.SubmittedSHA)
	assert.Empty(t, got.Detail)
	assert.Equal(t, got, f.get(t, "a"))
	entries := f.entries(t)
	last := entries[len(entries)-1]
	assert.Equal(t, task.EventSubmitted, last.Event)
	assert.Equal(t, "a", last.Task)
	assert.Equal(t, tip, last.Fields[task.FieldSHA])
}

func TestSubmitChecks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prepare func(t *testing.T, f *fixture, tk registry.Task)
		wantErr error
		wantIn  string
	}{
		{
			name: "bad modified tracked file",
			prepare: func(t *testing.T, f *fixture, tk registry.Task) {
				require.NoError(t, os.WriteFile(filepath.Join(tk.Worktree, "pkg/a/x.go"), []byte("changed\n"), fileMode))
			},
			wantErr: task.ErrDirty, wantIn: "pkg/a/x.go",
		},
		{
			name: "bad untracked file",
			prepare: func(t *testing.T, f *fixture, tk registry.Task) {
				require.NoError(t, os.WriteFile(filepath.Join(tk.Worktree, "pkg/a/new.go"), []byte("x\n"), fileMode))
			},
			wantErr: task.ErrDirty, wantIn: "pkg/a/new.go",
		},
		{
			name: "bad path outside scope",
			prepare: func(t *testing.T, f *fixture, tk registry.Task) {
				f.commitIn(t, tk.Worktree, "stray", map[string]string{"cmd/main.go": "package main\n", "pkg/ab/y.go": "x\n"})
			},
			wantErr: task.ErrOutOfScope, wantIn: "cmd/main.go, pkg/ab/y.go",
		},
		{
			name: "good shared and generated paths",
			prepare: func(t *testing.T, f *fixture, tk registry.Task) {
				f.commitIn(t, tk.Worktree, "shared", map[string]string{"go.mod": "module x\n", "gen/out.txt": "x\n"})
			},
		},
		{
			name: "edge ignored file does not make the tree dirty",
			prepare: func(t *testing.T, f *fixture, tk registry.Task) {
				require.NoError(t, os.MkdirAll(filepath.Join(tk.Worktree, "bin"), dirMode))
				require.NoError(t, os.WriteFile(filepath.Join(tk.Worktree, "bin/out"), []byte("x"), fileMode))
			},
		},
		{
			name: "edge rename out of scope is reported by both paths",
			prepare: func(t *testing.T, f *fixture, tk registry.Task) {
				f.RunIn(tk.Worktree, "mv", "pkg/a/x.go", "moved.go")
				f.RunIn(tk.Worktree, "commit", "-am", "move")
			},
			wantErr: task.ErrOutOfScope, wantIn: "moved.go",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			tk := readyTask(t, f, "a")
			tt.prepare(t, f, tk)

			got, err := submit(f, f.Dir, task.SubmitInput{ID: "a"})
			if tt.wantErr == nil {
				require.NoError(t, err)
				assert.Equal(t, registry.StateQueued, got.State)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
			assert.Contains(t, err.Error(), tt.wantIn)
			assert.Equal(t, registry.StateActive, f.get(t, "a").State, "failed submit changes nothing")
			assert.Len(t, f.entries(t), 1)
		})
	}
	t.Run("bad no commits", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		f.start(t, "a", "pkg/a")
		_, err := submit(f, f.Dir, task.SubmitInput{ID: "a"})
		require.ErrorIs(t, err, task.ErrNoCommits)
	})
}

func TestSubmitIgnoresCommitsLandedByOthers(t *testing.T) {
	t.Parallel()
	for _, synced := range []bool{false, true} {
		name := "good before sync"
		if synced {
			name = "good after sync"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			tk := readyTask(t, f, "a")
			f.commitIn(t, f.Dir, "other task landed", map[string]string{"other/landed.go": "package other\n"})
			if synced {
				res, err := task.Sync(context.Background(), f.Deps, f.Dir, "a")
				require.NoError(t, err)
				require.True(t, res.Rebased)
			}

			got, err := submit(f, tk.Worktree, task.SubmitInput{})
			require.NoError(t, err)
			assert.Equal(t, registry.StateQueued, got.State)
		})
	}
}

func TestSubmitSupersedes(t *testing.T) {
	t.Parallel()
	valid := registry.Supersede{Commit: "abcdef1", Path: "./pkg/a/x.go", Reason: "rewritten on purpose"}
	tests := []struct {
		name string
		want error
		in   []registry.Supersede
	}{
		{name: "bad short commit", in: []registry.Supersede{{Commit: "abcdef", Path: "p", Reason: "r"}}, want: task.ErrSupersede},
		{name: "bad non hex commit", in: []registry.Supersede{{Commit: "ghijklmn", Path: "p", Reason: "r"}}, want: task.ErrSupersede},
		{name: "bad empty path", in: []registry.Supersede{{Commit: "abcdef1", Reason: "r"}}, want: task.ErrSupersede},
		{name: "bad escaping path", in: []registry.Supersede{{Commit: "abcdef1", Path: "../x", Reason: "r"}}, want: task.ErrSupersede},
		{name: "bad blank reason", in: []registry.Supersede{{Commit: "abcdef1", Path: "p", Reason: "  "}}, want: task.ErrSupersede},
		{name: "bad second entry invalid", in: []registry.Supersede{valid, {Commit: "x", Path: "p", Reason: "r"}}, want: task.ErrSupersede},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			readyTask(t, f, "a")
			_, err := submit(f, f.Dir, task.SubmitInput{ID: "a", Supersedes: tt.in})
			require.ErrorIs(t, err, tt.want)
			assert.Equal(t, registry.StateActive, f.get(t, "a").State)
		})
	}
	t.Run("good stored with normalised path and full sha", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		readyTask(t, f, "a")
		long := registry.Supersede{Commit: "0123456789abcdef0123456789abcdef01234567", Path: "docs", Reason: "why"}
		got, err := submit(f, f.Dir, task.SubmitInput{ID: "a", Supersedes: []registry.Supersede{valid, long}})
		require.NoError(t, err)
		assert.Equal(t, []registry.Supersede{
			{Commit: "abcdef1", Path: "pkg/a/x.go", Reason: "rewritten on purpose"}, long,
		}, got.Supersedes)
		_, err = scope.Normalize(got.Supersedes[0].Path)
		require.NoError(t, err)
	})
	t.Run("good resubmit replaces the previous list", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		readyTask(t, f, "a")
		_, err := submit(f, f.Dir, task.SubmitInput{ID: "a", Supersedes: []registry.Supersede{valid}})
		require.NoError(t, err)
		tk := f.get(t, "a")
		tk.State = registry.StateRejected
		f.put(t, tk)

		second := registry.Supersede{Commit: "1234567", Path: "docs", Reason: "again"}
		got, err := submit(f, f.Dir, task.SubmitInput{ID: "a", Supersedes: []registry.Supersede{second}})
		require.NoError(t, err)
		assert.Equal(t, []registry.Supersede{second}, got.Supersedes)

		tk.State = registry.StateConflict
		f.put(t, tk)
		got, err = submit(f, f.Dir, task.SubmitInput{ID: "a"})
		require.NoError(t, err)
		assert.Empty(t, got.Supersedes, "an empty list replaces too")
	})
}

func TestSubmitStateAndIdentity(t *testing.T) {
	t.Parallel()
	for _, st := range []registry.State{registry.StateConflict, registry.StateRejected} {
		t.Run("good resubmit from "+string(st), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			tk := readyTask(t, f, "a")
			tk.State = st
			tk.Detail = "reason"
			f.put(t, tk)
			got, err := submit(f, f.Dir, task.SubmitInput{ID: "a"})
			require.NoError(t, err)
			assert.Equal(t, registry.StateQueued, got.State)
			assert.Empty(t, got.Detail)
		})
	}
	for _, st := range []registry.State{registry.StateQueued, registry.StateLanded, registry.StateAbandoned} {
		t.Run("bad state "+string(st), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			tk := readyTask(t, f, "a")
			tk.State = st
			f.put(t, tk)
			_, err := submit(f, f.Dir, task.SubmitInput{ID: "a"})
			require.ErrorIs(t, err, task.ErrState)
		})
	}
	t.Run("good id inferred from the branch in dir", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := readyTask(t, f, "a")
		got, err := submit(f, filepath.Join(tk.Worktree, "pkg"), task.SubmitInput{})
		require.NoError(t, err)
		assert.Equal(t, "a", got.ID)
	})
	t.Run("bad inferred id on the base checkout", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		readyTask(t, f, "a")
		_, err := submit(f, f.Dir, task.SubmitInput{})
		require.ErrorIs(t, err, task.ErrNotTaskBranch)
	})
	t.Run("bad unknown task", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		_, err := submit(f, f.Dir, task.SubmitInput{ID: "ghost"})
		require.ErrorIs(t, err, registry.ErrNotFound)
	})
	t.Run("bad invalid id", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		_, err := submit(f, f.Dir, task.SubmitInput{ID: "Bad Id"})
		require.ErrorIs(t, err, registry.ErrInvalidID)
	})
	t.Run("bad rebase in progress", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		f.commitIn(t, tk.Worktree, "edit f", map[string]string{"f.txt": "task\n"})
		f.commitIn(t, f.Dir, "edit f on base", map[string]string{"f.txt": "base\n"})
		res, err := task.Sync(context.Background(), f.Deps, tk.Worktree, "")
		require.NoError(t, err)
		require.False(t, res.Rebased)
		_, err = submit(f, tk.Worktree, task.SubmitInput{})
		require.ErrorIs(t, err, task.ErrRebaseInProgress)
	})
}

func TestAbandon(t *testing.T) {
	t.Parallel()
	t.Run("good live task is abandoned and left on disk", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := readyTask(t, f, "a")
		got, err := task.Abandon(context.Background(), f.Deps, f.Dir, "a")
		require.NoError(t, err)
		assert.Equal(t, registry.StateAbandoned, got.State)
		assert.Equal(t, got, f.get(t, "a"))
		assert.True(t, exists(tk.Worktree), "worktree stays")
		assert.Equal(t, tk.Branch, f.Run("rev-parse", "--abbrev-ref", tk.Branch))
		entries := f.entries(t)
		assert.Equal(t, task.EventAbandoned, entries[len(entries)-1].Event)
	})
	for _, st := range []registry.State{registry.StateQueued, registry.StateConflict, registry.StateRejected} {
		t.Run("good live state "+string(st), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			tk := f.start(t, "a", "pkg/a")
			tk.State = st
			f.put(t, tk)
			_, err := task.Abandon(context.Background(), f.Deps, f.Dir, "a")
			require.NoError(t, err)
		})
	}
	for _, st := range []registry.State{registry.StateLanded, registry.StateAbandoned} {
		t.Run("bad non-live state "+string(st), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			tk := f.start(t, "a", "pkg/a")
			tk.State = st
			f.put(t, tk)
			_, err := task.Abandon(context.Background(), f.Deps, f.Dir, "a")
			require.ErrorIs(t, err, task.ErrState)
			assert.Len(t, f.entries(t), 1)
		})
	}
	t.Run("bad unknown task", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		_, err := task.Abandon(context.Background(), f.Deps, f.Dir, "ghost")
		require.ErrorIs(t, err, registry.ErrNotFound)
	})
	t.Run("bad invalid id", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		_, err := task.Abandon(context.Background(), f.Deps, f.Dir, "")
		require.ErrorIs(t, err, registry.ErrInvalidID)
	})
}

const requireGreenConfig = baseConfig + "require_green: true\ngates:\n  - 'true'\n"

// greenKeyFor returns the key of the green record that `collab verify` writes for the task tip.
func greenKeyFor(t *testing.T, f *fixture, tk registry.Task, gates []string) green.Key {
	t.Helper()
	return green.Key{
		Tree:    f.RunIn(tk.Worktree, "rev-parse", "HEAD^{tree}"),
		BaseTip: f.RunIn(f.Dir, "rev-parse", "refs/heads/"+tk.Base),
		Gates:   green.GatesHash(gates),
	}
}

func TestSubmitRequireGreen(t *testing.T) {
	t.Parallel()
	gates := []string{"true"}
	tests := []struct {
		// record decides which record the test writes before it submits; nil writes none.
		record  func(t *testing.T, f *fixture, tk registry.Task) green.Key
		name    string
		wantErr string
	}{
		{name: "bad: no record", wantErr: "collab verify"},
		{
			name: "good: record for the head, base tip and gates",
			record: func(t *testing.T, f *fixture, tk registry.Task) green.Key {
				return greenKeyFor(t, f, tk, gates)
			},
		},
		{
			name: "bad: record for another tree",
			record: func(t *testing.T, f *fixture, tk registry.Task) green.Key {
				k := greenKeyFor(t, f, tk, gates)
				k.Tree = strings.Repeat("a", 40)
				return k
			},
			wantErr: "collab verify",
		},
		{
			name: "bad: record for another base tip",
			record: func(t *testing.T, f *fixture, tk registry.Task) green.Key {
				k := greenKeyFor(t, f, tk, gates)
				k.BaseTip = strings.Repeat("a", 40)
				return k
			},
			wantErr: "collab verify",
		},
		{
			name: "bad: record for another gate list",
			record: func(t *testing.T, f *fixture, tk registry.Task) green.Key {
				return greenKeyFor(t, f, tk, []string{"make e2e"})
			},
			wantErr: "collab verify",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, requireGreenConfig)
			tk := readyTask(t, f, "a")
			if tc.record != nil {
				require.NoError(t, green.Open(f.Common).Write(tc.record(t, f, tk), green.Record{Task: "a", Phase: green.PhaseVerify}))
			}

			got, err := submit(f, tk.Worktree, task.SubmitInput{})

			if tc.wantErr != "" {
				require.ErrorIs(t, err, task.ErrNotGreen)
				assert.Contains(t, err.Error(), tc.wantErr)
				assert.Equal(t, registry.StateActive, f.get(t, "a").State, "a refused submit queues nothing")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, registry.StateQueued, got.State)
		})
	}
}

func TestSubmitWithoutRequireGreenIgnoresRecords(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig+"gates:\n  - 'true'\n")
	tk := readyTask(t, f, "a")

	got, err := submit(f, tk.Worktree, task.SubmitInput{})

	require.NoError(t, err)
	assert.Equal(t, registry.StateQueued, got.State)
	assert.NoDirExists(t, filepath.Join(f.Common, "collab", "green"))
}

func TestSubmitOutOfScopeNamesTheFix(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := readyTask(t, f, "a")
	f.commitIn(t, tk.Worktree, "stray", map[string]string{"cmd/main.go": "package main\n"})

	_, err := submit(f, f.Dir, task.SubmitInput{ID: "a"})

	require.ErrorIs(t, err, task.ErrOutOfScope)
	assert.Contains(t, err.Error(), "changes outside the task scope: cmd/main.go (scope: pkg/a); fix: collab scope add a <prefix>, or revert the path")
}
