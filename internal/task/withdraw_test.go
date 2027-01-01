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
	t.Parallel()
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
	t.Parallel()
	h, _, _ := offered(t, false)

	_, err := task.Abandon(context.Background(), h.Deps, h.Dir, "a")

	require.NoError(t, err)
	assert.Equal(t, task.OfferWithdrawn, h.offers(t)["a"].State)
}

func TestAbandonByTheReceiverDoesNotWithdraw(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// The order to stop must reach the caller even when the offer file cannot be updated.
func TestAbandonNotifiesWhenTheOfferCannotBeWritten(t *testing.T) {
	t.Parallel()
	h, _, receiver := offered(t, true)
	offers := filepath.Dir(h.offerPath("a"))
	require.NoError(t, os.Chmod(offers, 0o500))                      // #nosec G302 -- a directory needs the execute bit
	t.Cleanup(func() { assert.NoError(t, os.Chmod(offers, 0o700)) }) // #nosec G302 -- a directory needs the execute bit
	var got []task.Offer
	var errs []error
	d := h.Deps
	d.Notify = func(o task.Offer, err error) { got, errs = append(got, o), append(errs, err) }

	_, err := task.Abandon(context.Background(), d, h.Dir, "a")

	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "a", got[0].Task)
	assert.Equal(t, receiver.SessionID, got[0].To)
	require.Error(t, errs[0])
}

// Without a readable record, the socket identifies the receiver.
func TestAbandonKnowsTheReceiverBySocket(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		caller    string
		socket    int
		withdrawn bool
	}{
		"receiver socket, no record":  {socket: 2},
		"another socket, no record":   {socket: 3, withdrawn: true},
		"a record wins over a socket": {caller: "session-3", socket: 2, withdrawn: true},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := offered(t, true)
			var w withdrawals
			d := w.watch(h.Deps, tc.caller)
			d.CallerSocket = h.peer(tc.socket, 0).Socket

			_, err := task.Abandon(context.Background(), d, h.Dir, "a")

			require.NoError(t, err)
			assert.Equal(t, tc.withdrawn, len(w.offers) == 1)
		})
	}
}

func TestStartRemovesTheOfferOfAReusedID(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"start", "adopt"} {
		t.Run(how, func(t *testing.T) {
			h, _, _ := offered(t, false)
			_, _, err := task.Remove(context.Background(), h.Deps, h.Dir, "a", false)
			require.NoError(t, err)
			require.FileExists(t, h.offerPath("a"))

			if how == "start" {
				h.start(t, "a", "a/")
			} else {
				h.RunIn(h.Dir, "checkout", "-q", "-b", "outside")
				h.commitIn(t, h.Dir, "work", map[string]string{"a/x.txt": "x\n"})
				h.RunIn(h.Dir, "checkout", "-q", "main")
				_, err = task.Adopt(context.Background(), h.Deps, h.Dir, task.AdoptInput{ID: "a", Ref: "outside", Owner: "peer-2", Scope: []string{"a/"}})
				require.NoError(t, err)
			}

			assert.NoFileExists(t, h.offerPath("a"))
		})
	}
}

func TestAbandonSucceedsWithABrokenOffer(t *testing.T) {
	t.Parallel()
	h, _, _ := offered(t, false)
	require.NoError(t, os.WriteFile(h.offerPath("a"), []byte("{"), fileMode))
	var w withdrawals

	_, err := task.Abandon(context.Background(), w.watch(h.Deps, ""), h.Dir, "a")

	require.NoError(t, err)
	assert.Equal(t, registry.StateAbandoned, h.get(t, "a").State)
	require.Len(t, w.errs, 1)
	require.ErrorIs(t, w.errs[0], task.ErrBadOffer)
}
