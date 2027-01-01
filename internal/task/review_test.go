package task_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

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
	t.Parallel()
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
	t.Parallel()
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

// A takeover moves a task that was not carried, so the offer has no previous owner.
func TestMovedTaskRefusesItsFormerHolder(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	former := h.peer(1, 0)
	tk, err := task.Start(context.Background(), h.Deps, h.Dir,
		task.StartInput{ID: "a", Owner: former.Label, Socket: former.Socket, Scope: []string{"a/"}})
	require.NoError(t, err)
	h.commitIn(t, tk.Worktree, "work", map[string]string{"a/x.txt": "x\n"})
	_, _, err = task.MoveTask(context.Background(), h.Deps, "a", former,
		func(registry.Task) string { return "take over" },
		func(string, []string) (string, bool) { return "/acc", true })
	require.NoError(t, err)

	_, err = task.Submit(context.Background(), as(h.Deps, former), h.Dir, task.SubmitInput{ID: "a"})
	require.ErrorIs(t, err, task.ErrState)
	_, err = task.Sync(context.Background(), as(h.Deps, former), h.Dir, "a")
	require.ErrorIs(t, err, task.ErrState)
	assert.ErrorContains(t, err, "moved to another session")
}

func TestCarryRefusesSyncAndRetryOfFormerHolder(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	tk, wip := h.held(t, sender, "a")
	require.NoError(t, os.Remove(wip))
	h.commitIn(t, tk.Worktree, "work", map[string]string{"a/x.txt": "x\n"})
	h.Write("f.txt", "two\n")
	h.Commit("base moves", "f.txt")
	head := h.RunIn(tk.Worktree, "rev-parse", "HEAD")
	_, _, err := h.carry(sender, "a", receiver)
	require.NoError(t, err)

	_, err = task.Sync(context.Background(), as(h.Deps, sender), h.Dir, "a")
	require.ErrorIs(t, err, task.ErrState)
	_, err = task.Retry(context.Background(), as(h.Deps, sender), h.Dir, task.RetryInput{
		ID:     "a",
		Verify: func(context.Context, string) (bool, error) { t.Error("verify ran"); return false, nil },
	})
	require.ErrorIs(t, err, task.ErrState)
	assert.Equal(t, head, h.RunIn(tk.Worktree, "rev-parse", "HEAD"))

	got, err := task.Sync(context.Background(), as(h.Deps, receiver), h.Dir, "a")
	require.NoError(t, err)
	assert.True(t, got.Rebased)
}

// /clear gives the receiver a new session id on the same socket.
func TestClearedReceiverKeepsAndAnswersItsOffer(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	h.offer(t, sender, "a", receiver)
	_, _, err := task.Accept(context.Background(), h.Deps, "a", receiver)
	require.NoError(t, err)
	cleared := receiver
	cleared.SessionID, cleared.Label = "session-cleared", "peer-cleared"

	assert.Empty(t, h.reap(t, sender, cleared))
	assert.Equal(t, registry.StateActive, h.get(t, "a").State)

	_, _, err = h.handoff(cleared, "b", cleared, h.peer(3, time.Hour))
	require.ErrorIs(t, err, task.ErrOnward)
	_, _, err = h.handoff(sender, "c", cleared)
	require.ErrorIs(t, err, task.ErrNoPeer, "it still has an open offer")

	_, err = task.Decline(context.Background(), h.Deps, "a", cleared)
	require.NoError(t, err)
}

func TestClearedReceiverOfCarriedTaskCanDecline(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	_, wip := h.held(t, sender, "a")
	_, _, err := h.carry(sender, "a", receiver)
	require.NoError(t, err)
	cleared := receiver
	cleared.SessionID = "session-cleared"

	_, err = task.Decline(context.Background(), h.Deps, "a", cleared)
	require.NoError(t, err)

	assert.Equal(t, sender.Label, h.get(t, "a").Owner)
	assert.True(t, h.movedFrom(t, "a", cleared))
	assert.FileExists(t, wip)
}

// A linear rebase does not replay a merge commit.
func TestSyncRefusesToDropMergeCommitContent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		extra   string
		refused bool
	}{
		"content only in the merge": {extra: "a/only-in-merge.txt", refused: true},
		"clean merge of base":       {},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, baseConfig)
			tk := f.committed(t, "a")
			f.Write("m.txt", "m\n")
			f.Commit("base moves", "m.txt")
			f.RunIn(tk.Worktree, "merge", "--no-ff", "--no-commit", "main")
			if tc.extra != "" {
				require.NoError(t, os.WriteFile(filepath.Join(tk.Worktree, tc.extra), []byte("x\n"), fileMode))
				f.RunIn(tk.Worktree, "add", "--", tc.extra)
			}
			f.RunIn(tk.Worktree, "commit", "-m", "merge main")
			tip := f.RunIn(tk.Worktree, "rev-parse", "HEAD")
			f.Write("n.txt", "n\n")
			f.Commit("base moves again", "n.txt")

			got, err := task.Sync(context.Background(), f.Deps, f.Dir, "a")

			if !tc.refused {
				require.NoError(t, err)
				assert.True(t, got.Rebased)
				return
			}
			require.ErrorIs(t, err, task.ErrState)
			assert.ErrorContains(t, err, tc.extra)
			assert.Equal(t, tip, f.RunIn(tk.Worktree, "rev-parse", "HEAD"))
			assert.FileExists(t, filepath.Join(tk.Worktree, tc.extra))
		})
	}
}

// A case-insensitive file system stores Lean4 and lean4 in one directory.
func TestProtectedPathsMatchInAnyLetterCase(t *testing.T) {
	t.Parallel()
	f := newFixture(t, protectConfig)
	f.start(t, "a", "pkg/a")

	_, err := amend(f, task.AmendInput{ID: "a", Add: []string{"LEAN4"}})
	require.ErrorIs(t, err, task.ErrProtected)

	ic := newFixture(t, intakeConfig)
	dir := ic.remote(t)
	ic.remoteBranch(t, dir, "feat/prot", map[string]string{"Lean4/m.lean": "m\n"})
	got, err := ic.intake(task.IntakeInput{})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, []string{"Lean4/m.lean"}, got[0].Protected)
}
