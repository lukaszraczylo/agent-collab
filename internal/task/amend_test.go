package task_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

func amend(f *fixture, in task.AmendInput) (registry.Task, error) {
	return task.Amend(context.Background(), f.Deps, f.Dir, in)
}

func lastEvent(t *testing.T, f *fixture) registry.Entry {
	t.Helper()
	all := f.entries(t)
	require.NotEmpty(t, all)
	return all[len(all)-1]
}

func TestAmendAddWidensScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a")

	got, err := amend(f, task.AmendInput{ID: "a", Add: []string{"./docs/", "lib"}})

	require.NoError(t, err)
	assert.Equal(t, []string{"pkg/a", "docs", "lib"}, got.Scope)
	assert.Equal(t, got.Scope, f.get(t, "a").Scope)
	ev := lastEvent(t, f)
	assert.Equal(t, task.EventScopeChanged, ev.Event)
	assert.Equal(t, "a", ev.Task)
	assert.Equal(t, "docs,lib", ev.Fields[task.FieldAdded])
	assert.Empty(t, ev.Fields[task.FieldRemoved])
	assert.Equal(t, "pkg/a,docs,lib", ev.Fields[task.FieldScope])
}

func TestAmendAddRefusedByLiveClaim(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a")
	f.start(t, "b", "pkg/b")

	for _, p := range []string{"pkg/b", "pkg/b/deep.go", "pkg", "PKG/B"} {
		_, err := amend(f, task.AmendInput{ID: "a", Add: []string{"docs", p}})

		require.ErrorIs(t, err, task.ErrScopeClash, p)
		assert.Contains(t, err.Error(), `task "b"`)
		assert.Equal(t, []string{"pkg/a"}, f.get(t, "a").Scope, "nothing applies when one prefix clashes")
	}
	assert.Equal(t, task.EventStarted, lastEvent(t, f).Event)
}

func TestAmendAddIgnoresAbandonedAndOwnClaims(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a")
	f.start(t, "b", "pkg/b")
	b := f.get(t, "b")
	b.State = registry.StateAbandoned
	f.put(t, b)

	got, err := amend(f, task.AmendInput{ID: "a", Add: []string{"pkg/b", "pkg"}})

	require.NoError(t, err)
	assert.Contains(t, got.Scope, "pkg/b")
	assert.Contains(t, got.Scope, "pkg", "a prefix over the task's own prefix is not a clash")
}

func TestAmendAddSharedPathIsExempt(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a")
	f.start(t, "b", "go.mod")

	got, err := amend(f, task.AmendInput{ID: "a", Add: []string{"go.mod"}})

	require.NoError(t, err)
	assert.Equal(t, []string{"pkg/a", "go.mod"}, got.Scope)
}

func TestAmendAddCoveredPrefixIsNoOp(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg")
	before := len(f.entries(t))

	got, err := amend(f, task.AmendInput{ID: "a", Add: []string{"pkg/a", "pkg", "pkg/x/y.go"}})

	require.NoError(t, err)
	assert.Equal(t, []string{"pkg"}, got.Scope)
	assert.Len(t, f.entries(t), before, "a no-op writes no journal event")
}

func TestAmendAddDeduplicatesRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a")

	got, err := amend(f, task.AmendInput{ID: "a", Add: []string{"docs", "docs/", "docs/x.md"}})

	require.NoError(t, err)
	assert.Equal(t, []string{"pkg/a", "docs"}, got.Scope)
}

func TestAmendAddRejectsBadInput(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a")

	for name, in := range map[string]task.AmendInput{
		"nothing to change": {ID: "a"},
		"escaping path":     {ID: "a", Add: []string{"../x"}},
		"absolute path":     {ID: "a", Add: []string{"/etc"}},
		"empty path":        {ID: "a", Add: []string{""}},
		"bad id":            {ID: "../a", Add: []string{"docs"}},
	} {
		_, err := amend(f, in)
		require.Error(t, err, name)
	}
	assert.Equal(t, []string{"pkg/a"}, f.get(t, "a").Scope)
}

func TestAmendUnknownTask(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)

	_, err := amend(f, task.AmendInput{ID: "zz", Add: []string{"docs"}})

	require.ErrorIs(t, err, registry.ErrNotFound)
}

func TestAmendStates(t *testing.T) {
	t.Parallel()
	for state, want := range map[registry.State]bool{
		registry.StateActive: true, registry.StateConflict: true, registry.StateRejected: true,
		registry.StateQueued: false, registry.StateLanded: false, registry.StateAbandoned: false,
	} {
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		tk.State = state
		f.put(t, tk)

		_, err := amend(f, task.AmendInput{ID: "a", Add: []string{"docs"}})

		if want {
			require.NoError(t, err, state)
			continue
		}
		require.ErrorIs(t, err, task.ErrState, state)
		assert.Equal(t, []string{"pkg/a"}, f.get(t, "a").Scope, state)
	}
}

func TestAmendQueuedNamesTheWayOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := f.start(t, "a", "pkg/a")
	tk.State = registry.StateQueued
	f.put(t, tk)

	_, err := amend(f, task.AmendInput{ID: "a", Add: []string{"docs"}})

	require.ErrorIs(t, err, task.ErrState)
	assert.Contains(t, err.Error(), "collab unsubmit")
	assert.Contains(t, err.Error(), "landing")
}

func TestAmendRemoveDropsUntouchedPrefix(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := f.start(t, "a", "pkg/a", "docs")
	f.commitIn(t, tk.Worktree, "work", map[string]string{"pkg/a/x.go": "package a\n"})

	got, err := amend(f, task.AmendInput{ID: "a", Remove: []string{"docs/"}})

	require.NoError(t, err)
	assert.Equal(t, []string{"pkg/a"}, got.Scope)
	ev := lastEvent(t, f)
	assert.Equal(t, task.EventScopeChanged, ev.Event)
	assert.Equal(t, "docs", ev.Fields[task.FieldRemoved])
	assert.Equal(t, "pkg/a", ev.Fields[task.FieldScope])
	assert.Empty(t, ev.Fields[task.FieldAdded])
}

func TestAmendRemoveRefusedWhenBranchTouchesPrefix(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := f.start(t, "a", "pkg/a", "docs")
	f.commitIn(t, tk.Worktree, "work", map[string]string{"docs/deep/x.md": "x\n"})

	_, err := amend(f, task.AmendInput{ID: "a", Remove: []string{"docs"}})

	require.ErrorIs(t, err, task.ErrScopeInUse)
	assert.Contains(t, err.Error(), "docs/deep/x.md")
	assert.Equal(t, []string{"pkg/a", "docs"}, f.get(t, "a").Scope)
}

func TestAmendRemoveRefusedForUncommittedChange(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, f *fixture, wt string){
		"untracked file": func(t *testing.T, _ *fixture, wt string) {
			require.NoError(t, os.MkdirAll(filepath.Join(wt, "docs", "deep"), dirMode))
			require.NoError(t, os.WriteFile(filepath.Join(wt, "docs", "deep", "new.md"), []byte("x\n"), fileMode))
		},
		"modified tracked file": func(t *testing.T, _ *fixture, wt string) {
			require.NoError(t, os.WriteFile(filepath.Join(wt, "f.txt"), []byte("changed\n"), fileMode))
		},
		"staged file": func(t *testing.T, f *fixture, wt string) {
			require.NoError(t, os.WriteFile(filepath.Join(wt, "docs.txt"), []byte("x\n"), fileMode))
			f.RunIn(wt, "add", "--", "docs.txt")
		},
	}
	remove := map[string]string{"untracked file": "docs", "modified tracked file": "f.txt", "staged file": "docs.txt"}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, baseConfig)
			tk := f.start(t, "a", "pkg/a", remove[name])
			change(t, f, tk.Worktree)

			_, err := amend(f, task.AmendInput{ID: "a", Remove: []string{remove[name]}})

			require.ErrorIs(t, err, task.ErrScopeInUse)
			assert.Equal(t, []string{"pkg/a", remove[name]}, f.get(t, "a").Scope)
		})
	}
}

func TestAmendRemoveIgnoresUncommittedChangeOutsidePrefix(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := f.start(t, "a", "pkg/a", "docs")
	require.NoError(t, os.WriteFile(filepath.Join(tk.Worktree, "f.txt"), []byte("changed\n"), fileMode))

	_, err := amend(f, task.AmendInput{ID: "a", Remove: []string{"docs"}})

	require.NoError(t, err)
}

func TestAmendRemoveRefusedForParentOfTouchedPath(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := f.start(t, "a", "pkg", "docs")
	f.commitIn(t, tk.Worktree, "work", map[string]string{"pkg/a/x.go": "package a\n"})

	_, err := amend(f, task.AmendInput{ID: "a", Remove: []string{"pkg"}})

	require.ErrorIs(t, err, task.ErrScopeInUse)
}

func TestAmendRemoveIgnoresBaseCommitsSinceStart(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a", "docs")
	f.Write("docs/landed.md", "x\n")
	f.Commit("another task landed docs", "docs/landed.md")

	_, err := amend(f, task.AmendInput{ID: "a", Remove: []string{"docs"}})

	require.NoError(t, err, "the three-dot diff skips commits that only the base has")
}

func TestAmendRemoveRefusesLastPrefix(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a", "docs")

	_, err := amend(f, task.AmendInput{ID: "a", Remove: []string{"pkg/a", "docs"}})

	require.ErrorIs(t, err, task.ErrScopeEmpty)
	assert.Equal(t, []string{"pkg/a", "docs"}, f.get(t, "a").Scope)
}

func TestAmendRemoveRefusesPrefixNotInScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a", "docs")

	_, err := amend(f, task.AmendInput{ID: "a", Remove: []string{"pkg/a/sub"}})

	require.ErrorIs(t, err, task.ErrNotInScope)
	assert.Contains(t, err.Error(), "pkg/a/sub")
}

func TestAmendAddAndRemoveTogether(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a")

	got, err := amend(f, task.AmendInput{ID: "a", Add: []string{"docs"}, Remove: []string{"pkg/a"}})

	require.NoError(t, err)
	assert.Equal(t, []string{"docs"}, got.Scope)
	ev := lastEvent(t, f)
	assert.Equal(t, "docs", ev.Fields[task.FieldAdded])
	assert.Equal(t, "pkg/a", ev.Fields[task.FieldRemoved])
}

func TestAmendFreesClaimForOtherTask(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.start(t, "a", "pkg/a", "docs")
	_, err := amend(f, task.AmendInput{ID: "a", Remove: []string{"docs"}})
	require.NoError(t, err)

	got := f.start(t, "b", "docs")

	assert.Equal(t, []string{"docs"}, got.Scope)
}

const protectConfig = baseConfig + "protect:\n  - lean4\n"

const refuseText = "needs coordinator approval: rerun with --allow-protected"

func protectEvents(t *testing.T, f *fixture) []registry.Entry {
	t.Helper()
	var out []registry.Entry
	for _, e := range f.entries(t) {
		if e.Event == task.EventProtectApproved {
			out = append(out, e)
		}
	}
	return out
}

func TestAmendAddProtectedPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		wantErr string
		scope   []string
		in      task.AmendInput
	}{
		{name: "bad prefix over a protect entry", in: task.AmendInput{ID: "a", Add: []string{"lean4/notes"}}, wantErr: "protected path lean4: " + refuseText},
		{name: "bad prefix over the config file", in: task.AmendInput{ID: "a", Add: []string{".collab.yaml"}}, wantErr: "protected path .collab.yaml: " + refuseText},
		{name: "bad root prefix covers protected paths", in: task.AmendInput{ID: "a", Add: []string{"."}}, wantErr: refuseText},
		{name: "good prefix off the protected paths", in: task.AmendInput{ID: "a", Add: []string{"docs"}}, scope: []string{"pkg/a", "docs"}},
		{
			name: "good prefix over a protect entry with the flag",
			in:   task.AmendInput{ID: "a", Add: []string{"lean4"}, AllowProtected: true}, scope: []string{"pkg/a", "lean4"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, protectConfig)
			f.start(t, "a", "pkg/a")

			got, err := amend(f, tt.in)

			if tt.wantErr != "" {
				require.ErrorIs(t, err, task.ErrProtected)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Equal(t, []string{"pkg/a"}, f.get(t, "a").Scope)
				assert.False(t, f.get(t, "a").AllowProtected)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.scope, got.Scope)
			assert.Equal(t, tt.in.AllowProtected, f.get(t, "a").AllowProtected)
			assert.Len(t, protectEvents(t, f), map[bool]int{true: 1, false: 0}[tt.in.AllowProtected])
		})
	}
}

func TestAmendApproveOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t, protectConfig)
	f.start(t, "a", "pkg/a")

	got, err := amend(f, task.AmendInput{ID: "a", AllowProtected: true})

	require.NoError(t, err)
	assert.True(t, got.AllowProtected)
	assert.Equal(t, []string{"pkg/a"}, got.Scope)
	ev := protectEvents(t, f)
	require.Len(t, ev, 1)
	assert.Equal(t, "a", ev[0].Task)
	assert.Equal(t, "tester", ev[0].Fields[task.FieldOwner])
	for _, e := range f.entries(t) {
		assert.NotEqual(t, task.EventScopeChanged, e.Event, "an approval changes no scope")
	}

	_, err = amend(f, task.AmendInput{ID: "a", AllowProtected: true})
	require.NoError(t, err)
	assert.Len(t, protectEvents(t, f), 1, "a second approval journals nothing")

	_, err = amend(f, task.AmendInput{ID: "a", Add: []string{"lean4"}})
	require.NoError(t, err, "an approved task needs no flag for a protected prefix")
}

func TestAmendApproveQueuedTask(t *testing.T) {
	t.Parallel()
	f := newFixture(t, protectConfig)
	readyTask(t, f, "q")
	queued, err := submit(f, f.Dir, task.SubmitInput{ID: "q"})
	require.NoError(t, err)

	got, err := amend(f, task.AmendInput{ID: "q", AllowProtected: true})

	require.NoError(t, err, "an approval must not force an unsubmit")
	assert.True(t, got.AllowProtected)
	assert.Equal(t, registry.StateQueued, got.State)
	assert.Equal(t, queued.SubmittedSHA, got.SubmittedSHA)
	assert.Equal(t, queued.Scope, got.Scope)

	_, err = amend(f, task.AmendInput{ID: "q", Add: []string{"docs"}, AllowProtected: true})
	require.ErrorIs(t, err, task.ErrState, "a scope change of a queued task stays refused")
}

func TestAmendNothingToChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t, protectConfig)
	f.start(t, "a", "pkg/a")

	_, err := amend(f, task.AmendInput{ID: "a"})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--allow-protected")
}

func TestStartAllowProtected(t *testing.T) {
	t.Parallel()
	f := newFixture(t, protectConfig)

	got, err := task.Start(context.Background(), f.Deps, f.Dir, task.StartInput{ID: "a", Owner: "boss", Scope: []string{"lean4"}, AllowProtected: true})

	require.NoError(t, err)
	assert.True(t, got.AllowProtected)
	ev := protectEvents(t, f)
	require.Len(t, ev, 1)
	assert.Equal(t, "boss", ev[0].Fields[task.FieldOwner])

	plain := f.start(t, "b", "pkg/b")
	assert.False(t, plain.AllowProtected)
	assert.Len(t, protectEvents(t, f), 1)
}
