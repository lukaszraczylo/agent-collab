package task_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const many = 12

// limitedFixture is a handoff fixture whose base config has a handoff section.
func limitedFixture(t *testing.T, limits string) *handoffFixture {
	t.Helper()
	h := newHandoffFixture(t)
	h.Write(".collab.yaml", baseConfig+"handoff: "+limits+"\n")
	h.Commit("limits", ".collab.yaml")
	return h
}

func TestSpawnsHaveNoLimitByDefault(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	sender := h.peer(1, 0)
	for i := range many {
		_, err := h.reserve(sender)
		require.NoError(t, err, i)
	}
	_, _, err := h.spawn(sender, "a")
	require.NoError(t, err)
}

func TestOffersHaveNoLimitByDefault(t *testing.T) {
	t.Parallel()
	h := newHandoffFixture(t)
	self, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	for i := range many {
		id := fmt.Sprintf("t%d", i)
		h.offer(t, self, id, receiver)
		_, err := task.Decline(context.Background(), h.Deps, id, receiver)
		require.NoError(t, err)
	}
}

func TestConfiguredSpawnLimit(t *testing.T) {
	t.Parallel()
	h := limitedFixture(t, "{max_spawned: 1}")
	sender := h.peer(1, 0)
	_, err := h.reserve(sender)
	require.NoError(t, err)

	_, err = h.reserve(sender)
	require.ErrorIs(t, err, task.ErrSpawnLimit)
	_, _, err = h.spawn(sender, "a")
	require.ErrorIs(t, err, task.ErrSpawnLimit)
}

func TestConfiguredOfferLimit(t *testing.T) {
	t.Parallel()
	h := limitedFixture(t, "{max_offers_per_hour: 1}")
	self, receiver := h.peer(1, 0), h.peer(2, time.Hour)
	h.offer(t, self, "a", receiver)
	_, err := task.Decline(context.Background(), h.Deps, "a", receiver)
	require.NoError(t, err)

	_, _, err = h.handoff(self, "b", receiver)
	require.ErrorIs(t, err, task.ErrRateLimited)
	_, _, err = h.spawn(self, "b")
	require.ErrorIs(t, err, task.ErrRateLimited)

	h.now = h.now.Add(2 * time.Hour)
	receiver.IdleSince = h.now.Add(-time.Hour)
	_, _, err = h.handoff(self, "b", receiver)
	require.NoError(t, err)
}
