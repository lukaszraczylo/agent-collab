package task_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

type withdrawals struct {
	offers []task.Offer
	errs   []error
}

func (w *withdrawals) watch(d task.Deps, caller string) task.Deps {
	d.Caller = caller
	d.Notify = func(o task.Offer, err error) {
		if err != nil {
			w.errs = append(w.errs, err)
			return
		}
		w.offers = append(w.offers, o)
	}
	return d
}

func offered(t *testing.T, accept bool) (h *handoffFixture, sender, receiver peers.Peer) {
	t.Helper()
	h = newHandoffFixture(t)
	sender, receiver = h.peer(1, 0), h.peer(2, time.Hour)
	h.offer(t, sender, "a", receiver)
	if accept {
		_, _, err := task.Accept(context.Background(), h.Deps, "a", receiver)
		require.NoError(t, err)
	}
	return h, sender, receiver
}

func TestAbandonWithdrawsTheOffer(t *testing.T) {
	for name, tc := range map[string]struct {
		caller string
		accept bool
		remove bool
	}{
		"offered, from a terminal": {},
		"accepted, by the sender":  {caller: "session-1", accept: true},
		"accepted, with removal":   {caller: "session-3", accept: true, remove: true},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, receiver := offered(t, tc.accept)
			var w withdrawals
			d := w.watch(h.Deps, tc.caller)

			var err error
			if tc.remove {
				_, _, err = task.Remove(context.Background(), d, h.Dir, "a", false)
			} else {
				_, err = task.Abandon(context.Background(), d, h.Dir, "a")
			}
			require.NoError(t, err)

			o := h.offers(t)["a"]
			assert.Equal(t, task.OfferWithdrawn, o.State)
			assert.Equal(t, h.now, o.ClosedAt)
			assert.Equal(t, []task.Offer{o}, w.offers)
			assert.Empty(t, w.errs)
			assert.Contains(t, h.events(t, "a"), task.EventHandoffWithdrawn)
			assert.Empty(t, h.reap(t, receiver), "a closed offer stays withdrawn")

			_, _, err = task.Accept(context.Background(), h.Deps, "a", receiver)
			require.ErrorIs(t, err, task.ErrState)
		})
	}
}

func TestAbandonWithdrawsWithoutNotify(t *testing.T) {
	h, _, _ := offered(t, false)

	_, err := task.Abandon(context.Background(), h.Deps, h.Dir, "a")

	require.NoError(t, err)
	assert.Equal(t, task.OfferWithdrawn, h.offers(t)["a"].State)
}

func TestAbandonByTheReceiverDoesNotWithdraw(t *testing.T) {
	h, _, receiver := offered(t, true)
	var w withdrawals

	_, err := task.Abandon(context.Background(), w.watch(h.Deps, receiver.SessionID), h.Dir, "a")
	require.NoError(t, err)

	assert.Empty(t, w.offers)
	closed := h.reap(t, receiver)
	require.Len(t, closed, 1)
	assert.Equal(t, task.OfferDone, closed[0].State)
}

func TestAbandonLeavesClosedAndForeignOffers(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, h *handoffFixture, receiver peers.Peer){
		"declined": func(t *testing.T, h *handoffFixture, receiver peers.Peer) {
			t.Helper()
			_, err := task.Decline(context.Background(), h.Deps, "a", receiver)
			require.NoError(t, err)
			tk := h.get(t, "a")
			tk.State = registry.StateActive
			h.put(t, tk)
		},
		"another owner": func(t *testing.T, h *handoffFixture, _ peers.Peer) {
			t.Helper()
			tk := h.get(t, "a")
			tk.Owner = "someone-else"
			h.put(t, tk)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, receiver := offered(t, false)
			change(t, h, receiver)
			before := h.offers(t)["a"]
			var w withdrawals

			_, err := task.Abandon(context.Background(), w.watch(h.Deps, ""), h.Dir, "a")
			require.NoError(t, err)

			assert.Equal(t, before, h.offers(t)["a"])
			assert.Empty(t, w.offers)
		})
	}
}

func TestAbandonSucceedsWithABrokenOffer(t *testing.T) {
	h, _, _ := offered(t, false)
	require.NoError(t, os.WriteFile(h.offerPath("a"), []byte("{"), fileMode))
	var w withdrawals

	_, err := task.Abandon(context.Background(), w.watch(h.Deps, ""), h.Dir, "a")

	require.NoError(t, err)
	assert.Equal(t, registry.StateAbandoned, h.get(t, "a").State)
	require.Len(t, w.errs, 1)
	require.ErrorIs(t, w.errs[0], task.ErrBadOffer)
}
