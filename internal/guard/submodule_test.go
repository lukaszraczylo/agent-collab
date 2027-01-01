package guard_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/guard"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestRevertGuardSubmoduleBump(t *testing.T) {
	t.Parallel()
	s := newScenario(t, nil)
	r := s.repo
	r.HiddenSubmodule("lib", testrepo.LinkSHA("1"))
	s.baseSHA = r.Run("rev-parse", "HEAD")
	r.StageGitlink(r.Dir, "lib", testrepo.LinkSHA("2"))
	r.Run("commit", "-m", "feat: bump lib")
	tip := r.Run("rev-parse", "HEAD")
	r.Run("checkout", "-q", "-b", "task")
	r.StageGitlink(r.Dir, "lib", testrepo.LinkSHA("1"))
	r.Run("commit", "-m", "revert the bump")
	head := r.Run("rev-parse", "HEAD")
	r.Run("config", "diff.submodule", "log")

	got, err := guard.New(r.Git).Run(t.Context(), check.Input{
		Config: &config.Config{}, Dir: r.Dir, BaseSHA: s.baseSHA, BaseTip: tip, Head: head, Task: registry.Task{},
	})

	require.NoError(t, err)
	require.NotEmpty(t, check.Blocking(got))
	assert.Equal(t, "lib", got[0].Path)
}
