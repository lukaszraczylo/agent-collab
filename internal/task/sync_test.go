package task_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

func syncTask(f *fixture, dir, id string) (task.SyncResult, error) {
	return task.Sync(context.Background(), f.Deps, dir, id)
}

func rebaseActive(f *fixture, wt string) bool {
	p := f.RunIn(wt, "rev-parse", "--path-format=absolute", "--git-path", "rebase-merge")
	return exists(p)
}

func TestSyncClean(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := readyTask(t, f, "a")
	baseTip := f.commitIn(t, f.Dir, "other work", map[string]string{"other/y.go": "package other\n"})

	res, err := syncTask(f, tk.Worktree, "")
	require.NoError(t, err)

	assert.True(t, res.Rebased)
	assert.Empty(t, res.Conflicts)
	assert.Equal(t, baseTip, f.RunIn(tk.Worktree, "merge-base", "main", "agent/a"), "branch now sits on the base tip")
	assert.Equal(t, "agent/a", f.RunIn(tk.Worktree, "symbolic-ref", "--short", "HEAD"))
	after := f.get(t, "a")
	assert.Equal(t, tk.BaseSHA, after.BaseSHA, "BaseSHA is not touched")
	assert.Equal(t, registry.StateActive, after.State)
	assert.Len(t, f.entries(t), 1, "sync journals nothing")
}

func TestSyncNothingToDo(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	readyTask(t, f, "a")
	res, err := syncTask(f, f.Dir, "a")
	require.NoError(t, err)
	assert.True(t, res.Rebased)
}

func TestSyncConflict(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*fixture, registry.Task, []string) {
		t.Helper()
		f := newFixture(t, baseConfig)
		tk := f.start(t, "a", "pkg/a")
		f.commitIn(t, tk.Worktree, "task edits f", map[string]string{"f.txt": "task\n", "pkg/a/ok.go": "x\n"})
		before := f.Run("rev-parse", "main")
		first := f.commitIn(t, f.Dir, "base edit one", map[string]string{"f.txt": "base one\n"})
		second := f.commitIn(t, f.Dir, "base edit two", map[string]string{"f.txt": "base two\n"})
		f.commitIn(t, f.Dir, "unrelated", map[string]string{"other.txt": "o\n"})
		return f, tk, []string{before, first, second}
	}

	t.Run("good conflict lists base commits newest first with the landing task", func(t *testing.T) {
		t.Parallel()
		f, tk, shas := setup(t)
		tip := f.Run("rev-parse", "main")
		require.NoError(t, f.Reg.Journal(registry.Entry{Event: "landed", Task: "older", Fields: map[string]string{
			"base_before": shas[0], "base_after": shas[1],
		}}))
		require.NoError(t, f.Reg.Journal(registry.Entry{Event: "landed", Task: "newer", Fields: map[string]string{
			"base_before": shas[1], "base_after": tip,
		}}))

		res, err := syncTask(f, tk.Worktree, "a")
		require.NoError(t, err)

		assert.False(t, res.Rebased)
		require.Len(t, res.Conflicts, 1)
		fc := res.Conflicts[0]
		assert.Equal(t, "f.txt", fc.Path)
		require.Len(t, fc.Commits, 2)
		assert.Equal(t, task.CommitInfo{SHA: shas[2], Subject: "base edit two", Task: "newer"}, fc.Commits[0])
		assert.Equal(t, task.CommitInfo{SHA: shas[1], Subject: "base edit one", Task: "older"}, fc.Commits[1])
		assert.True(t, rebaseActive(f, tk.Worktree), "rebase stays in progress")
		_, headErr := f.Git.Run(context.Background(), tk.Worktree, "symbolic-ref", "-q", "HEAD")
		assert.Equal(t, 1, gitx.ExitCode(headErr), "HEAD is detached mid-rebase")
		assert.Equal(t, tk.BaseSHA, f.get(t, "a").BaseSHA)
		assert.Equal(t, registry.StateActive, f.get(t, "a").State)
	})
	t.Run("edge no landed entry leaves the task unknown", func(t *testing.T) {
		t.Parallel()
		f, tk, shas := setup(t)
		res, err := syncTask(f, tk.Worktree, "")
		require.NoError(t, err)
		require.Len(t, res.Conflicts, 1)
		require.Len(t, res.Conflicts[0].Commits, 2)
		assert.Equal(t, shas[2], res.Conflicts[0].Commits[0].SHA)
		assert.Empty(t, res.Conflicts[0].Commits[0].Task)
	})
	t.Run("edge landed entry with an unreachable sha is skipped", func(t *testing.T) {
		t.Parallel()
		f, tk, shas := setup(t)
		bogus := "0123456789abcdef0123456789abcdef01234567"
		require.NoError(t, f.Reg.Journal(registry.Entry{Event: "landed", Task: "gone", Fields: map[string]string{"base_before": bogus, "base_after": bogus + "0"}}))
		require.NoError(t, f.Reg.Journal(registry.Entry{Event: "landed", Task: "real", Fields: map[string]string{"base_before": shas[0], "base_after": shas[1]}}))
		res, err := syncTask(f, tk.Worktree, "")
		require.NoError(t, err)
		assert.Equal(t, "real", res.Conflicts[0].Commits[1].Task)
	})
	t.Run("bad second sync while the rebase is in progress", func(t *testing.T) {
		t.Parallel()
		f, tk, _ := setup(t)
		_, err := syncTask(f, tk.Worktree, "")
		require.NoError(t, err)
		for _, id := range []string{"", "a"} {
			_, err = syncTask(f, tk.Worktree, id)
			require.ErrorIs(t, err, task.ErrRebaseInProgress, "id %q", id)
			assert.Contains(t, err.Error(), "rebase --continue")
		}
	})
	t.Run("good worker resolves and continues", func(t *testing.T) {
		t.Parallel()
		f, tk, _ := setup(t)
		_, err := syncTask(f, tk.Worktree, "")
		require.NoError(t, err)
		f.Write(".worktrees/a/f.txt", "resolved\n")
		f.RunIn(tk.Worktree, "add", "f.txt")
		f.RunIn(tk.Worktree, "-c", "core.editor=true", "rebase", "--continue")
		assert.False(t, rebaseActive(f, tk.Worktree))
		assert.Equal(t, "agent/a", f.RunIn(tk.Worktree, "symbolic-ref", "--short", "HEAD"))
		assert.Equal(t, f.Run("rev-parse", "main"), f.RunIn(tk.Worktree, "merge-base", "main", "agent/a"))
	})
}

func TestSyncFailures(t *testing.T) {
	t.Parallel()
	t.Run("bad dirty worktree", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := readyTask(t, f, "a")
		f.Write(".worktrees/a/pkg/a/untracked.go", "x\n")
		_, err := syncTask(f, tk.Worktree, "")
		require.ErrorIs(t, err, task.ErrDirty)
		assert.Contains(t, err.Error(), "untracked.go")
	})
	t.Run("bad unknown task", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		_, err := syncTask(f, f.Dir, "ghost")
		require.ErrorIs(t, err, registry.ErrNotFound)
	})
	t.Run("bad id not inferable on the base checkout", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		_, err := syncTask(f, f.Dir, "")
		require.ErrorIs(t, err, task.ErrNotTaskBranch)
	})
	t.Run("bad rebase fails without conflicts and is aborted", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, baseConfig)
		tk := readyTask(t, f, "a")
		f.commitIn(t, f.Dir, "other work", map[string]string{"other/y.go": "package other\n"})
		f.Run("config", "commit.gpgsign", "true")
		f.Run("config", "gpg.program", "false")
		tipBefore := f.RunIn(tk.Worktree, "rev-parse", "agent/a")

		_, err := syncTask(f, tk.Worktree, "")

		require.Error(t, err)
		assert.Contains(t, err.Error(), "rebase failed")
		assert.False(t, rebaseActive(f, tk.Worktree), "rebase aborted")
		assert.Equal(t, tipBefore, f.RunIn(tk.Worktree, "rev-parse", "agent/a"), "branch untouched")
		assert.Equal(t, "agent/a", f.RunIn(tk.Worktree, "symbolic-ref", "--short", "HEAD"))
	})
}

func TestSyncUsesWorktreeOfTaskNotDir(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := readyTask(t, f, "a")
	f.commitIn(t, f.Dir, "other work", map[string]string{"other/y.go": "package other\n"})
	_, err := syncTask(f, f.Dir, "a")
	require.NoError(t, err)
	assert.Equal(t, "main", f.Run("symbolic-ref", "--short", "HEAD"))
	assert.True(t, exists(filepath.Join(tk.Worktree, "other", "y.go")))
}

func TestSyncConflictWithUnreadableJournal(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := f.start(t, "a", "pkg/a")
	f.commitIn(t, tk.Worktree, "task edits f", map[string]string{"f.txt": "task\n"})
	f.commitIn(t, f.Dir, "base edit", map[string]string{"f.txt": "base\n"})
	journal := filepath.Join(f.Common, "collab", "journal.jsonl")
	require.NoError(t, os.Remove(journal))
	require.NoError(t, os.Mkdir(journal, dirMode))

	res, err := syncTask(f, tk.Worktree, "a")

	require.NoError(t, err, "attribution is best effort")
	require.Len(t, res.Conflicts, 1)
	require.Len(t, res.Conflicts[0].Commits, 1)
	assert.Equal(t, "base edit", res.Conflicts[0].Commits[0].Subject)
	assert.Empty(t, res.Conflicts[0].Commits[0].Task)
	assert.True(t, rebaseActive(f, tk.Worktree))
}

func TestSyncRefusesQueuedTask(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := readyTask(t, f, "a")
	_, err := submit(f, tk.Worktree, task.SubmitInput{ID: "a"})
	require.NoError(t, err)
	f.commitIn(t, f.Dir, "other work", map[string]string{"other/y.go": "package other\n"})
	before := f.RunIn(tk.Worktree, "rev-parse", "HEAD")

	_, err = syncTask(f, tk.Worktree, "a")

	require.ErrorIs(t, err, task.ErrState)
	assert.Contains(t, err.Error(), "collab unsubmit")
	assert.Equal(t, before, f.RunIn(tk.Worktree, "rev-parse", "HEAD"), "the branch must not move")
	assert.Equal(t, registry.StateQueued, f.get(t, "a").State)
}

func TestSyncLinearisesWithRebaseMergesConfigured(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	tk := readyTask(t, f, "a")
	f.commitIn(t, f.Dir, "base work", map[string]string{"other/y.go": "package other\n"})
	f.RunIn(tk.Worktree, "merge", "--no-ff", "-m", "merge base", "main")
	f.commitIn(t, f.Dir, "more base work", map[string]string{"other/z.go": "package other\n"})
	f.Run("config", "rebase.rebaseMerges", "true")

	res, err := syncTask(f, tk.Worktree, "a")
	require.NoError(t, err)

	assert.True(t, res.Rebased)
	assert.Empty(t, f.RunIn(tk.Worktree, "rev-list", "--merges", "main..HEAD"))
}
