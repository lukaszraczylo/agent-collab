package task_test

import (
	"context"
	"encoding/json"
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

// held starts a task that self owns and leaves an uncommitted file in its worktree.
func (h *handoffFixture) held(t *testing.T, self peers.Peer, id string) (registry.Task, string) {
	t.Helper()
	tk, err := task.Start(context.Background(), h.Deps, h.Dir,
		task.StartInput{ID: id, Owner: self.Label, Socket: self.Socket, Scope: []string{id + "/"}})
	require.NoError(t, err)
	wip := filepath.Join(tk.Worktree, "wip.txt")
	require.NoError(t, os.WriteFile(wip, []byte("uncommitted"), fileMode))
	return tk, wip
}

func (h *handoffFixture) carry(self peers.Peer, id string, live ...peers.Peer) (task.Offer, registry.Task, error) {
	return task.Handoff(context.Background(), h.Deps, h.Dir, task.HandoffInput{ID: id, NoBrief: true}, self, live)
}

func (h *handoffFixture) movedFrom(t *testing.T, id string, p peers.Peer) bool {
	t.Helper()
	moved, err := task.MovedFrom(h.Deps, id, p.SessionID, p.Socket)
	require.NoError(t, err)
	return moved
}

func TestCarryOffersHeldTask(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	before, wip := h.held(t, sender, "a")

	o, tk, err := h.carry(sender, "a", receiver)
	require.NoError(t, err)

	assert.Equal(t, sender.Label, o.Previous)
	assert.Equal(t, receiver.Label, tk.Owner)
	assert.Empty(t, tk.Socket)
	assert.Equal(t, before.Worktree, tk.Worktree)
	assert.Equal(t, before.Branch, tk.Branch)
	assert.Contains(t, o.Brief, "uds:"+sender.Socket)
	assert.Contains(t, o.Brief, "git log main..HEAD")
	assert.Equal(t, "uncommitted", readFile(t, wip))
	assert.True(t, h.movedFrom(t, "a", sender))
	assert.False(t, h.movedFrom(t, "a", receiver))

	_, _, err = task.Accept(context.Background(), h.Deps, "a", receiver)
	require.NoError(t, err)
	assert.True(t, h.movedFrom(t, "a", sender))
	_, _, err = h.carry(receiver, "a", receiver, h.peer(3, time.Hour))
	require.ErrorIs(t, err, task.ErrOnward)
}

func TestCarryReturnsTask(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		end   func(*testing.T, *handoffFixture, peers.Peer)
		state task.OfferState
	}{
		"declined": {state: task.OfferDeclined, end: func(t *testing.T, h *handoffFixture, r peers.Peer) {
			_, err := task.Decline(context.Background(), h.Deps, "a", r)
			require.NoError(t, err)
		}},
		"expired": {state: task.OfferExpired, end: func(t *testing.T, h *handoffFixture, r peers.Peer) {
			h.now = h.now.Add(6 * time.Minute)
			h.reap(t, r)
		}},
		"lost": {state: task.OfferLost, end: func(t *testing.T, h *handoffFixture, _ peers.Peer) { h.reap(t) }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHandoffFixture(t)
			sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
			_, wip := h.held(t, sender, "a")
			_, _, err := h.carry(sender, "a", receiver)
			require.NoError(t, err)

			tc.end(t, h, receiver)

			got := h.get(t, "a")
			assert.Equal(t, registry.StateActive, got.State)
			assert.Equal(t, sender.Label, got.Owner)
			assert.Equal(t, sender.Socket, got.Socket)
			assert.Equal(t, tc.state, h.offers(t)["a"].State)
			assert.False(t, h.movedFrom(t, "a", sender))
			assert.True(t, h.movedFrom(t, "a", receiver))
			assert.Equal(t, "uncommitted", readFile(t, wip))
			assert.NotContains(t, h.events(t, "a"), task.EventAbandoned)

			_, _, err = h.carry(sender, "a", h.peer(3, time.Hour))
			require.NoError(t, err)
		})
	}
}

// A carry that stopped between its two writes leaves the task with its sender.
func TestCarryHalfStored(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	before, _ := h.held(t, sender, "a")
	_, _, err := h.carry(sender, "a", receiver)
	require.NoError(t, err)
	h.put(t, before)

	h.reap(t, receiver)

	assert.Equal(t, registry.StateActive, h.get(t, "a").State)
	assert.Equal(t, sender.Label, h.get(t, "a").Owner)
	assert.False(t, h.movedFrom(t, "a", sender))
}

func TestCarryRefused(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver, other := h.peer(1, 0), h.peer(2, time.Hour), h.peer(3, 0)
	tk, _ := h.held(t, sender, "a")

	_, _, err := h.carry(other, "a", receiver)
	require.ErrorIs(t, err, task.ErrState)
	assert.ErrorContains(t, err, "not held")

	_, _, err = h.carry(sender, "absent", receiver)
	require.ErrorIs(t, err, registry.ErrNotFound)

	tk.State = registry.StateQueued
	h.put(t, tk)
	_, _, err = h.carry(sender, "a", receiver)
	require.ErrorIs(t, err, task.ErrState)
	assert.ErrorContains(t, err, "collab unsubmit")

	assert.False(t, exists(h.offerPath("a")))
}

func TestCarryToSpawnedSession(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender := h.peer(1, 0)
	_, wip := h.held(t, sender, "a")
	in := task.HandoffInput{ID: "a", Brief: "go on"}

	o, tk, sp, err := task.HandoffSpawn(context.Background(), h.Deps, h.Dir, in, sender, nil,
		func([]string) (string, bool) { return "/acc", true })
	require.NoError(t, err)
	assert.Equal(t, sender.Label, o.Previous)
	assert.Equal(t, o.ToLabel, tk.Owner)

	require.NoError(t, task.CancelSpawn(context.Background(), h.Deps, sp.Token))

	assert.Equal(t, registry.StateActive, h.get(t, "a").State)
	assert.Equal(t, sender.Label, h.get(t, "a").Owner)
	assert.False(t, h.movedFrom(t, "a", sender))
	assert.Equal(t, "uncommitted", readFile(t, wip))
}

// A usage limit of the receiver moves the carried task, which still goes back to its sender.
func TestCarryThenTakeover(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	_, wip := h.held(t, sender, "a")
	in := task.HandoffInput{ID: "a", Brief: "finish the parser"}
	_, _, err := task.Handoff(context.Background(), h.Deps, h.Dir, in, sender, []peers.Peer{receiver})
	require.NoError(t, err)
	ids, err := task.Held(h.Deps, sender)
	require.NoError(t, err)
	assert.Empty(t, ids, "a failed sender must not move the task of its receiver")

	o, sp, err := task.MoveTask(context.Background(), h.Deps, "a", receiver,
		func(registry.Task) string { return "take over" },
		func(string, []string) (string, bool) { return "/acc", true })
	require.NoError(t, err)
	assert.Equal(t, sender.Label, o.Previous)
	assert.Equal(t, "finish the parser", o.Original)

	require.NoError(t, task.CancelSpawn(context.Background(), h.Deps, sp.Token))

	assert.Equal(t, registry.StateActive, h.get(t, "a").State)
	assert.Equal(t, sender.Label, h.get(t, "a").Owner)
	assert.False(t, h.movedFrom(t, "a", sender))
	assert.True(t, h.movedFrom(t, "a", receiver))
	assert.Equal(t, "uncommitted", readFile(t, wip))
}

func TestCarryOfferFileCompatibility(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	h.offer(t, sender, "new", receiver)
	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(readFile(t, h.offerPath("new"))), &raw))
	assert.NotContains(t, raw, "previous")

	raw["previous"] = "bad label\n"
	data, err := json.Marshal(raw)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(h.offerPath("new"), data, fileMode))
	_, err = task.Offers(h.Deps)
	require.ErrorIs(t, err, task.ErrBadOffer)
}

func TestHandoffWithoutBrief(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)

	o, _, err := task.Handoff(context.Background(), h.Deps, h.Dir,
		task.HandoffInput{ID: "a", Scope: []string{"a/"}, NoBrief: true}, sender, []peers.Peer{receiver})
	require.NoError(t, err)

	assert.Contains(t, o.Brief, "SendMessage")
	assert.Contains(t, o.Brief, "uds:"+sender.Socket)
	assert.Empty(t, o.Previous)
}

// /clear gives the receiver a new session id on the same socket.
func TestCarrySurvivesClearInReceiver(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	h.held(t, sender, "a")
	_, _, err := h.carry(sender, "a", receiver)
	require.NoError(t, err)
	_, _, err = task.Accept(context.Background(), h.Deps, "a", receiver)
	require.NoError(t, err)

	cleared := receiver
	cleared.SessionID = "session-cleared"
	assert.Empty(t, h.reap(t, cleared))
	assert.Equal(t, receiver.Label, h.get(t, "a").Owner)
}

func TestCarrySubmitRefusesFormerHolder(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	tk, wip := h.held(t, sender, "a")
	require.NoError(t, os.Remove(wip))
	h.commitIn(t, tk.Worktree, "work", map[string]string{"a/x.txt": "x\n"})
	_, _, err := h.carry(sender, "a", receiver)
	require.NoError(t, err)
	submit := func(p peers.Peer) error {
		d := h.Deps
		d.Caller, d.CallerSocket = p.SessionID, p.Socket
		_, err := task.Submit(context.Background(), d, h.Dir, task.SubmitInput{ID: "a"})
		return err
	}

	require.ErrorIs(t, submit(sender), task.ErrState)
	assert.Equal(t, registry.StateActive, h.get(t, "a").State)
	require.NoError(t, submit(receiver))
}

// A receiver that gave a carried task back stays denied when the task goes to another session.
func TestCarryAgainDeniesReturnedReceiver(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, first, second := h.peer(1, 0), h.peer(2, time.Hour), h.peer(3, time.Hour)
	h.held(t, sender, "a")
	_, _, err := h.carry(sender, "a", first)
	require.NoError(t, err)
	_, _, err = task.Accept(context.Background(), h.Deps, "a", first)
	require.NoError(t, err)
	_, err = task.Decline(context.Background(), h.Deps, "a", first)
	require.NoError(t, err)

	o, _, err := h.carry(sender, "a", second)
	require.NoError(t, err)

	assert.True(t, o.MovedFrom(first.SessionID, first.Socket))
	assert.True(t, o.MovedFrom("session-cleared", first.Socket))
	assert.False(t, o.MovedFrom(second.SessionID, second.Socket))
}

func TestTakeoverAfterReturnDeniesReturnedReceiver(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	h.held(t, sender, "a")
	move := func() (task.Offer, task.Spawn, error) {
		return task.MoveTask(context.Background(), h.Deps, "a", sender,
			func(registry.Task) string { return "take over" },
			func(string, []string) (string, bool) { return "/acc", true })
	}
	for range 2 {
		_, _, err := h.carry(sender, "a", receiver)
		require.NoError(t, err)
		_, err = task.Decline(context.Background(), h.Deps, "a", receiver)
		require.NoError(t, err)
	}

	o, _, err := move()
	require.NoError(t, err, "returned receivers are not moves")

	assert.True(t, o.MovedFrom(receiver.SessionID, receiver.Socket))
}

// A returned receiver that later moves the task on counts as a move.
func TestReturnedReceiverThatMovesCounts(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	tk, _ := h.held(t, sender, "a")
	_, _, err := h.carry(sender, "a", receiver)
	require.NoError(t, err)
	_, err = task.Decline(context.Background(), h.Deps, "a", receiver)
	require.NoError(t, err)
	tk.Owner, tk.Socket = receiver.Label, receiver.Socket
	h.put(t, tk)
	holder := receiver
	move := func() error {
		o, _, err := task.MoveTask(context.Background(), h.Deps, "a", holder,
			func(registry.Task) string { return "take over" },
			func(string, []string) (string, bool) { return "/acc", true })
		holder = h.peer(3, 0)
		holder.Label = o.ToLabel
		return err
	}

	require.NoError(t, move())
	require.NoError(t, move())
	require.ErrorIs(t, move(), task.ErrMoved)
}
