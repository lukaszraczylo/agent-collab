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
