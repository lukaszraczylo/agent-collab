package queue_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/treelock"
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

func TestLandHoldsTaskBlockedByUntrackedBaseFile(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ untracked, added string }{
		"same path":           {untracked: "new.txt", added: "new.txt"},
		"file over directory": {untracked: "new", added: "new/a.txt"},
		"directory over file": {untracked: "new/a.txt", added: "new"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, plainCfg, nil)
			e.addTask("t1", map[string]string{c.added: "task\n"})
			e.addTask("t2", map[string]string{"b.txt": "b\n"})
			local := filepath.Join(e.repo.Dir, c.untracked)
			require.NoError(t, os.MkdirAll(filepath.Dir(local), dirMode))
			require.NoError(t, os.WriteFile(local, []byte("local\n"), fileMode))

			out := e.mustLand()

			require.Len(t, out, 2)
			assert.Equal(t, registry.StateQueued, out[0].State)
			assert.Equal(t, []string{c.untracked}, out[0].Held)
			assert.Contains(t, out[0].Detail, c.untracked)
			assert.Equal(t, registry.StateLanded, out[1].State, out[1].Detail)
			assert.Equal(t, registry.StateQueued, e.task("t1").State)
			assert.Len(t, e.events(queue.EventBaseBlocked), 1)
			got, err := os.ReadFile(local) // #nosec G304 -- path under the test repository
			require.NoError(t, err)
			assert.Equal(t, "local\n", string(got))

			require.NoError(t, os.RemoveAll(filepath.Join(e.repo.Dir, "new")))
			require.NoError(t, os.RemoveAll(filepath.Join(e.repo.Dir, "new.txt")))
			out = e.mustLand()
			require.Len(t, out, 1)
			assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
		})
	}
}

func TestLandIgnoresUnrelatedAndIgnoredUntrackedBaseFiles(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, map[string]string{".gitignore": "*.ign\n"})
	wt := e.worktreePath("t1")
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	require.NoError(t, os.WriteFile(filepath.Join(wt, "x.ign"), []byte("task\n"), fileMode))
	e.git(wt, "add", "-f", "--", "x.ign")
	e.git(wt, "commit", "-m", "add ignored")
	e.setTask("t1", func(task *registry.Task) { task.SubmittedSHA = e.git(wt, "rev-parse", "HEAD") })
	for _, p := range []string{"x.ign", "unrelated.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(e.repo.Dir, p), []byte("local\n"), fileMode))
	}

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateQueued, out[0].State, out[0].Detail)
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

func TestVerifyKeepsTreeThatAnotherRunHolds(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	task := e.addTask("t1", map[string]string{"a.txt": "a\n"})
	root, err := queue.EnsureLandRoot(context.Background(), e.repo.Git, e.common)
	require.NoError(t, err)
	tree := filepath.Join(root, "_verify-t1")
	require.NoError(t, os.MkdirAll(tree, dirMode))
	inUse := filepath.Join(tree, "in-use")
	require.NoError(t, os.WriteFile(inUse, nil, fileMode))
	release, err := treelock.Hold(tree)
	require.NoError(t, err)
	defer func() { require.NoError(t, release()) }()

	_, err = queue.Verify(context.Background(), queue.VerifyOptions{
		Git: e.repo.Git, Sh: e.opts.Sh, Reg: e.reg, Cfg: &config.Config{}, Task: task,
		Dir: task.Worktree, CommonDir: e.common, BaseTip: e.baseSHA(),
	})

	require.ErrorIs(t, err, treelock.ErrBusy)
	assert.FileExists(t, inUse)
}
