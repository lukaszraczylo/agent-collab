package queue_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestLandIgnoresUserRebaseMerges(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.git(e.common, "config", "rebase.rebaseMerges", "true")
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	wt := e.worktreePath("t1")
	e.git(wt, "checkout", "-b", "side", "HEAD~1")
	e.commitIn(wt, "side", map[string]string{"s.txt": "s\n"})
	e.git(wt, "checkout", registry.BranchFor("t1"))
	e.git(wt, "merge", "--no-ff", "-m", "merge side", "side")
	e.setTask("t1", func(task *registry.Task) { task.SubmittedSHA = e.git(wt, "rev-parse", "HEAD") })
	e.commitOnMain("main moves", map[string]string{"m.txt": "m\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	e.requireLinearHistory()
}
