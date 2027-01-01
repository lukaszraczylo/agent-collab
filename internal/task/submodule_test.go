package task_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/task"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestSubmitSeesHiddenSubmodule(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.HiddenSubmodule("vendor/lib", testrepo.LinkSHA("1"))
	tk := readyTask(t, f, "a")
	f.StageGitlink(tk.Worktree, "vendor/lib", testrepo.LinkSHA("2"))
	f.RunIn(tk.Worktree, "commit", "-m", "bump")

	_, err := submit(f, f.Dir, task.SubmitInput{ID: "a"})

	require.ErrorIs(t, err, task.ErrOutOfScope)
	require.ErrorContains(t, err, "vendor/lib")
}

func TestAmendRemoveSeesHiddenSubmodule(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.HiddenSubmodule("vendor/lib", testrepo.LinkSHA("1"))
	tk := f.start(t, "a", "pkg/a", "vendor/lib")
	f.StageGitlink(tk.Worktree, "vendor/lib", testrepo.LinkSHA("2"))
	f.RunIn(tk.Worktree, "commit", "-m", "bump")

	_, err := amend(f, task.AmendInput{ID: "a", Remove: []string{"vendor/lib"}})

	require.ErrorIs(t, err, task.ErrScopeInUse)
	require.ErrorContains(t, err, "vendor/lib")
}

func TestSyncSeesHiddenSubmoduleInAMergeCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	f.HiddenSubmodule("vendor/lib", testrepo.LinkSHA("1"))
	tk := readyTask(t, f, "a")
	f.commitIn(t, f.Dir, "base work", map[string]string{"other/y.go": "package other\n"})
	f.RunIn(tk.Worktree, "merge", "--no-ff", "--no-commit", "main")
	f.StageGitlink(tk.Worktree, "vendor/lib", testrepo.LinkSHA("2"))
	f.RunIn(tk.Worktree, "commit", "-m", "merge base")

	_, err := syncTask(f, f.Dir, "a")

	require.ErrorIs(t, err, task.ErrState)
	require.ErrorContains(t, err, "vendor/lib")
}
