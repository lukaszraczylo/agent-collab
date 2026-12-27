package queue_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// mergeMain merges main into the worktree of id, adds extra to the merge commit and queues the new tip.
func (e *env) mergeMain(id string, extra map[string]string) string {
	e.t.Helper()
	wt := e.worktreePath(id)
	e.git(wt, "merge", "--no-ff", "--no-commit", baseBranch)
	for p, c := range extra {
		require.NoError(e.t, os.WriteFile(filepath.Join(wt, p), []byte(c), fileMode))
		e.git(wt, "add", "--", p)
	}
	e.git(wt, "commit", "-m", id+" merge main")
	tip := e.git(wt, "rev-parse", "HEAD")
	e.setTask(id, func(t *registry.Task) { t.SubmittedSHA = tip })
	return tip
}

func TestLandRejectsMergeCommitContentThatRebaseDrops(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	before := e.commitOnMain("main moves", map[string]string{"m.txt": "m\n"})
	tip := e.mergeMain("t1", map[string]string{"only-in-merge.txt": "x\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateRejected, out[0].State)
	assert.Contains(t, out[0].Detail, "only-in-merge.txt")
	assert.Equal(t, before, e.baseSHA())
	assert.Equal(t, tip, e.git(e.common, "rev-parse", "refs/heads/"+registry.BranchFor("t1")))
	assert.FileExists(t, filepath.Join(e.worktreePath("t1"), "only-in-merge.txt"))
}

func TestLandAcceptsCleanMergeOfBase(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	e.commitOnMain("main moves", map[string]string{"m.txt": "m\n"})
	e.mergeMain("t1", nil)
	e.commitOnMain("main moves again", map[string]string{"n.txt": "n\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	e.requireLinearHistory()
}

func TestLandDoesNotMoveOtherBranches(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.git(e.common, "config", "rebase.updateRefs", "true")
	e.addTask("t1", map[string]string{"a.txt": "a\n"}, map[string]string{"b.txt": "b\n"})
	mid := e.git(e.worktreePath("t1"), "rev-parse", "HEAD~1")
	e.git(e.common, "branch", "side", mid)
	e.commitOnMain("main moves", map[string]string{"m.txt": "m\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	assert.Equal(t, mid, e.git(e.common, "rev-parse", "refs/heads/side"))
}
