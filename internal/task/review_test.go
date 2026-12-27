package task_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

// committed starts a task with one commit in its worktree.
func (f *fixture) committed(t *testing.T, id string) registry.Task {
	t.Helper()
	tk := f.start(t, id, id+"/")
	f.commitIn(t, tk.Worktree, "work", map[string]string{id + "/x.txt": "x\n"})
	return tk
}

func as(d task.Deps, p peers.Peer) task.Deps {
	d.Caller, d.CallerSocket = p.SessionID, p.Socket
	return d
}

func TestSubmitAndSyncRefuseDetachedHead(t *testing.T) {
	f := newFixture(t, baseConfig)
	tk := f.committed(t, "a")
	f.RunIn(tk.Worktree, "checkout", "--detach")
	head := f.commitIn(t, tk.Worktree, "detached work", map[string]string{"a/y.txt": "y\n"})

	_, err := task.Submit(context.Background(), f.Deps, f.Dir, task.SubmitInput{ID: "a"})
	require.ErrorIs(t, err, task.ErrState)
	assert.ErrorContains(t, err, "agent/a")
	_, err = task.Sync(context.Background(), f.Deps, f.Dir, "a")
	require.ErrorIs(t, err, task.ErrState)

	assert.Equal(t, registry.StateActive, f.get(t, "a").State)
	assert.Equal(t, head, f.RunIn(tk.Worktree, "rev-parse", "HEAD"))
}

func TestSyncDoesNotMoveOtherBranches(t *testing.T) {
	f := newFixture(t, baseConfig)
	tk := f.committed(t, "a")
	f.RunIn(tk.Worktree, "branch", "keep")
	before := f.RunIn(tk.Worktree, "rev-parse", "keep")
	f.commitIn(t, tk.Worktree, "more", map[string]string{"a/y.txt": "y\n"})
	f.Write("f.txt", "two\n")
	f.Commit("base moves", "f.txt")
	f.RunIn(f.Dir, "config", "rebase.updateRefs", "true")

	got, err := task.Sync(context.Background(), f.Deps, f.Dir, "a")
	require.NoError(t, err)
	require.True(t, got.Rebased)

	assert.Equal(t, before, f.RunIn(tk.Worktree, "rev-parse", "keep"))
}
