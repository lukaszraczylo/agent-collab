package task_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const workAccount = "/home/u/.claude-work"

func pickWork([]string) (string, bool) { return workAccount, true }

// child is the session that a spawn starts.
func (h *handoffFixture) child(n int) peers.Peer {
	p := h.peer(n, 0)
	p.Account = workAccount
	return p
}

// running makes every socket in the list count as a live process.
func (h *handoffFixture) running(sockets ...string) {
	h.Deps.Running = func(s string) bool { return slices.Contains(sockets, s) }
}

func (h *handoffFixture) spawn(self peers.Peer, id string) (task.Offer, task.Spawn, error) {
	in := task.HandoffInput{ID: id, Scope: []string{id + "/"}, Brief: "do the " + id + " work"}
	o, _, s, err := task.HandoffSpawn(context.Background(), h.Deps, h.Dir, in, self, []peers.Peer{self}, pickWork)
	return o, s, err
}

func (h *handoffFixture) bind(t *testing.T, token string, p peers.Peer) bool {
	t.Helper()
	ok, err := task.BindSpawn(context.Background(), h.Deps, token, p, task.Process{})
	require.NoError(t, err)
	return ok
}

func (h *handoffFixture) owner(t *testing.T, id string) (registry.State, string) {
	t.Helper()
	got, err := h.Deps.Reg.Get(id)
	require.NoError(t, err)
	return got.State, got.Owner
}

func TestSpawnOfferBindsOnce(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, child := h.peer(1, 0), h.child(2)
	o, s, err := h.spawn(sender, "a")
	require.NoError(t, err)
	assert.Empty(t, o.To)
	assert.Equal(t, workAccount, s.Account)
	assert.Regexp(t, `^[0-9a-f]{32}$`, s.Token)
	h.running(child.Socket)

	assert.False(t, h.bind(t, "00000000000000000000000000000000", child), "wrong token")
	assert.False(t, h.bind(t, "../../x", child), "malformed token")
	other := child
	other.Account = "/home/u/.claude"
	assert.False(t, h.bind(t, s.Token, other), "another account inherited the variable")
	assert.Empty(t, h.offers(t)["a"].To)

	assert.True(t, h.bind(t, s.Token, child))
	bound := h.offers(t)["a"]
	assert.Equal(t, child.SessionID, bound.To)
	assert.Equal(t, child.Label, bound.ToLabel)
	_, owner := h.owner(t, "a")
	assert.Equal(t, child.Label, owner)

	assert.False(t, h.bind(t, s.Token, h.child(3)), "a token binds once")
	assert.True(t, h.bind(t, s.Token, child), "the same process stays spawned")

	_, _, err = task.Accept(context.Background(), h.Deps, "a", child)
	require.NoError(t, err)
}

func TestSpawnUnboundOfferLivesUntilItExpires(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender := h.peer(1, 0)
	_, s, err := h.spawn(sender, "a")
	require.NoError(t, err)

	h.now = h.now.Add(4 * time.Minute)
	assert.Empty(t, h.reap(t, sender))

	h.now = h.now.Add(2 * time.Minute)
	closed := h.reap(t, sender)
	require.Len(t, closed, 1)
	assert.Equal(t, task.OfferExpired, closed[0].State)
	state, _ := h.owner(t, "a")
	assert.Equal(t, registry.StateAbandoned, state)

	child := h.child(2)
	h.running(child.Socket)
	assert.True(t, h.bind(t, s.Token, child), "a late session is still a spawned one")
	assert.Empty(t, h.offers(t)["a"].To)
}

// A reap can hold a peer list read before the new session recorded itself.
func TestSpawnBoundOfferSurvivesAStaleList(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, child := h.peer(1, 0), h.child(2)
	_, s, err := h.spawn(sender, "a")
	require.NoError(t, err)
	h.running(child.Socket)
	require.True(t, h.bind(t, s.Token, child))

	assert.Empty(t, h.reap(t, sender))
}

func TestSpawnLimit(t *testing.T) {
	t.Parallel()
	h := limitedFixture(t, "{max_spawned: 2}")
	sender, child := h.peer(1, 0), h.child(2)
	_, first, err := h.spawn(sender, "a")
	require.NoError(t, err)
	_, err = task.ReserveSpawn(context.Background(), h.Deps, h.Dir, sender, workAccount)
	require.NoError(t, err)

	_, _, err = h.spawn(sender, "b")
	require.ErrorIs(t, err, task.ErrSpawnLimit)
	_, err = task.ReserveSpawn(context.Background(), h.Deps, h.Dir, sender, workAccount)
	require.ErrorIs(t, err, task.ErrSpawnLimit)
	assert.False(t, exists(h.offerPath("b")))

	h.running(child.Socket)
	require.True(t, h.bind(t, first.Token, child))
	h.now = h.now.Add(6 * time.Minute)
	_, err = task.ReserveSpawn(context.Background(), h.Deps, h.Dir, sender, workAccount)
	require.NoError(t, err, "the unbound record stops counting, the live session still counts")
	_, err = task.ReserveSpawn(context.Background(), h.Deps, h.Dir, sender, workAccount)
	require.ErrorIs(t, err, task.ErrSpawnLimit)

	h.running()
	_, err = task.ReserveSpawn(context.Background(), h.Deps, h.Dir, sender, workAccount)
	require.NoError(t, err, "a session that ended frees its place")
}

func TestSpawnedSessionCannotSpawnOrHandOff(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	self, receiver := h.child(1), h.peer(2, time.Hour)
	self.Spawned = true

	_, _, err := h.handoff(self, "a", receiver)
	require.ErrorIs(t, err, task.ErrSpawned)
	_, _, err = h.spawn(self, "a")
	require.ErrorIs(t, err, task.ErrSpawned)
	_, err = task.ReserveSpawn(context.Background(), h.Deps, h.Dir, self, workAccount)
	require.ErrorIs(t, err, task.ErrSpawned)
	assert.False(t, exists(h.offerPath("a")))
}

func TestCancelSpawnReleasesTheTask(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender := h.peer(1, 0)
	_, s, err := h.spawn(sender, "a")
	require.NoError(t, err)

	require.NoError(t, task.CancelSpawn(context.Background(), h.Deps, s.Token))

	assert.False(t, h.offers(t)["a"].Open())
	state, _ := h.owner(t, "a")
	assert.Equal(t, registry.StateAbandoned, state)
	for range 2 {
		_, err = task.ReserveSpawn(context.Background(), h.Deps, h.Dir, sender, workAccount)
		require.NoError(t, err, "a cancelled spawn does not count")
	}
}

func TestHandoffSpawnWithoutAccount(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	in := task.HandoffInput{ID: "a", Scope: []string{"a/"}, Brief: "b"}
	none := func([]string) (string, bool) { return "", false }

	_, _, _, err := task.HandoffSpawn(context.Background(), h.Deps, h.Dir, in, h.peer(1, 0), nil, none)

	require.ErrorIs(t, err, task.ErrNoAccount)
	assert.False(t, exists(h.offerPath("a")))
}

func TestAbandonClosesAnUnboundOffer(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	_, _, err := h.spawn(h.peer(1, 0), "a")
	require.NoError(t, err)

	_, err = task.Abandon(context.Background(), h.Deps, h.Dir, "a")
	require.NoError(t, err)

	assert.Equal(t, task.OfferWithdrawn, h.offers(t)["a"].State)
}

func (h *handoffFixture) reserve(self peers.Peer) (task.Spawn, error) {
	return task.ReserveSpawn(context.Background(), h.Deps, h.Dir, self, workAccount)
}

func TestSpawnLateBindPastTheLimit(t *testing.T) {
	t.Parallel()
	h := limitedFixture(t, "{max_spawned: 2}")
	sender := h.peer(1, 0)
	var spawns []task.Spawn
	for range 2 {
		s, err := h.reserve(sender)
		require.NoError(t, err)
		spawns = append(spawns, s)
	}
	h.now = h.now.Add(6 * time.Minute)
	for range 2 {
		s, err := h.reserve(sender)
		require.NoError(t, err)
		spawns = append(spawns, s)
	}
	var sockets []string
	for i, s := range spawns[:3] {
		child := h.child(i + 2)
		sockets = append(sockets, child.Socket)
		h.running(sockets...)
		assert.True(t, h.bind(t, s.Token, child), "a late session past the limit is still marked")
	}

	_, err := h.reserve(sender)

	require.ErrorIs(t, err, task.ErrSpawnLimit)
}

func TestSpawnedProcess(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	child := h.child(2)
	s, err := h.reserve(h.peer(1, 0))
	require.NoError(t, err)
	h.running(child.Socket)
	require.True(t, h.bind(t, s.Token, child))

	got, err := task.SpawnedProcess(h.Deps, []int{77, 2})
	require.NoError(t, err)
	assert.True(t, got)
	got, err = task.SpawnedProcess(h.Deps, []int{77})
	require.NoError(t, err)
	assert.False(t, got)

	h.running()
	got, err = task.SpawnedProcess(h.Deps, []int{2})
	require.NoError(t, err)
	assert.False(t, got, "a later process can reuse the pid of a session that ended")
}

func TestSpawnUnreadableRecordCountsUntilItIsOld(t *testing.T) {
	t.Parallel()
	h := limitedFixture(t, "{max_spawned: 2}")
	sender := h.peer(1, 0)
	dir := filepath.Join(h.Common, "collab", "spawns")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, strings.Repeat("a", 32)+".json")
	require.NoError(t, os.WriteFile(path, []byte("{"), 0o600))
	require.NoError(t, os.Chtimes(path, h.now, h.now))

	_, err := h.reserve(sender)
	require.NoError(t, err, "one of two places is free")
	_, err = h.reserve(sender)
	require.ErrorIs(t, err, task.ErrSpawnLimit)
	assert.FileExists(t, path)

	h.now = h.now.Add(25 * time.Hour)
	_, err = h.reserve(sender)
	require.NoError(t, err)
	assert.NoFileExists(t, path)
}

func TestRetireRepeatsAfterAFailedRelease(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender, child := h.peer(1, 0), h.child(2)
	child.Spawned = true
	_, s, err := h.spawn(sender, "a")
	require.NoError(t, err)
	h.running(child.Socket)
	require.True(t, h.bind(t, s.Token, child))

	var ended int
	retire := func() error {
		return task.Retire(context.Background(), h.Deps,
			func() (peers.Peer, error) { return child, nil },
			func(peers.Peer, task.Process) error { return nil },
			func(peers.Peer) error { ended++; return nil }, true)
	}
	journal := filepath.Join(h.Common, "collab", "journal.jsonl")
	require.NoError(t, os.Remove(journal))
	require.NoError(t, os.Mkdir(journal, dirMode))
	require.ErrorContains(t, retire(), "release task")
	require.Zero(t, ended)
	require.NoError(t, os.Remove(journal))

	require.NoError(t, retire())
	assert.Equal(t, 1, ended)
	require.ErrorIs(t, retire(), task.ErrKeep)
}
