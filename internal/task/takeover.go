package task

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Journal events of a takeover.
const (
	EventMoved         = "task-moved"
	EventAccountFailed = "account-failed"
)

const (
	fieldAccount = "account"
	// maxMoves bounds how often one task goes to another session.
	maxMoves = 2
	// failureSpan is how long an account that ran out stays out of the pick.
	failureSpan = time.Hour
)

// ErrMoved means a task was moved as often as it can be.
var ErrMoved = errors.New("the task moved too often")

// move is what a task and its offer held before MoveTask.
type move struct {
	prev   Offer
	before registry.Task
	stored bool // the task had an offer
}

// Held returns the ids of the unfinished tasks that the session of self holds.
func Held(d Deps, self peers.Peer) ([]string, error) {
	tasks, err := d.Reg.List()
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	var (
		ids    []string
		failed []error
	)
	for _, t := range tasks {
		_, held, err := d.holding(t, self)
		if err != nil {
			failed = append(failed, err)
		}
		if held {
			ids = append(ids, t.ID)
		}
	}
	return ids, errors.Join(failed...)
}

// owns reports whether self owns t, by its label or because it started it under an earlier one.
func owns(t registry.Task, self peers.Peer) bool {
	return t.Owner == self.Label || t.Socket != "" && t.Socket == self.Socket
}

// holding returns the open offer that covers t, if any, and whether self holds t: by that
// offer, or because self owns it.
func (d Deps) holding(t registry.Task, self peers.Peer) (Offer, bool, error) {
	if !unfinished(t) {
		return Offer{}, false, nil
	}
	o, err := d.readOffer(t.ID)
	if errors.Is(err, registry.ErrNotFound) {
		return Offer{}, owns(t, self), nil
	}
	if err != nil {
		return Offer{}, false, err
	}
	if !o.Open() || o.ToLabel != t.Owner {
		return Offer{}, owns(t, self), nil
	}
	return o, owns(t, self) || o.ReceivedBy(self.SessionID, self.Socket), nil
}

// MoveTask offers a task that self holds to a new session, which the caller starts on the
// account that pick returns. The task keeps its worktree and branch. pick gets the session
// that sent the task, empty when self did, and the accounts of the spawns not yet bound.
func MoveTask(ctx context.Context, d Deps, id string, self peers.Peer, brief func(registry.Task) string,
	pick func(sender string, pending []string) (string, bool),
) (Offer, Spawn, error) {
	var (
		offer Offer
		spawn Spawn
	)
	err := withLock(ctx, d.Reg, func() error {
		t, err := d.Reg.Get(id)
		if err != nil {
			return err
		}
		old, held, err := d.holding(t, self)
		if err != nil {
			return err
		}
		if !held {
			return fmt.Errorf("%w: task %q is not held by this session", ErrState, id)
		}
		// The list stays after an offer closes, so the limit holds for the task.
		prev, err := d.readOffer(id)
		if err != nil && !errors.Is(err, registry.ErrNotFound) {
			return err
		}
		stored, former := err == nil, prev.Former
		if prev.moves() >= maxMoves {
			return fmt.Errorf("%w: task %q", ErrMoved, id)
		}
		next := Offer{From: self.SessionID, FromLabel: self.Label, Socket: self.Socket}
		sender := ""
		if old.From != "" && old.From != self.SessionID {
			next.From, next.FromLabel, next.Socket, sender = old.From, old.FromLabel, old.Socket, old.From
		}
		cfg, err := loadBaseConfig(ctx, d.Git, t.Worktree, t)
		if err != nil {
			return err
		}
		pending, err := d.checkSpawnLimit(cfg.Handoff.MaxSpawned)
		if err != nil {
			return err
		}
		account, ok := pick(sender, pending)
		if !ok {
			return ErrNoAccount
		}
		rec, err := d.newSpawn(account, id)
		if err != nil {
			return err
		}
		before := t
		t.Owner, t.Socket = spawnLabel+rec.Token[:spawnLabelLen], ""
		next.CreatedAt, next.Task, next.ToLabel, next.Brief = d.now(), id, t.Owner, brief(t)
		if slices.Contains(prev.Returned, self.SessionID) {
			former = without(former, self.SessionID)
		}
		next.State, next.Spawn, next.Former = OfferOffered, rec.Token, append(former, self.SessionID)
		next.Returned = without(prev.Returned, self.SessionID)
		next.FormerSockets = append(prev.FormerSockets, self.Socket)
		next.Previous = old.Previous
		// The brief of a takeover is fixed text; only that of a handoff is original.
		next.Original = old.Original
		if len(old.Former) == 0 || old.Previous != "" && old.Original == "" {
			next.Original = old.Brief
		}
		if err := d.Reg.Put(t); err != nil {
			return errors.Join(fmt.Errorf("store task %q: %w", id, err), d.removeSpawn(rec.Token))
		}
		err = d.writeOffer(next)
		if err == nil {
			err = d.journalSpawn(id)
		}
		if err == nil {
			err = d.journalOffer(EventMoved, next, t.Scope)
		}
		if err != nil {
			return errors.Join(err, d.restoreOffer(id, prev, stored), d.Reg.Put(before), d.removeSpawn(rec.Token))
		}
		offer, spawn = next, Spawn{Token: rec.Token, Account: account, moved: &move{before: before, prev: prev, stored: stored}}
		return nil
	})
	if err != nil {
		return Offer{}, Spawn{}, err
	}
	return offer, spawn, nil
}

// HoldsByOffer reports whether self holds task id as the receiver of an open offer, so that
// the offer closes and the task goes back when the session cannot continue.
func HoldsByOffer(d Deps, id string, self peers.Peer) (bool, error) {
	t, err := d.Reg.Get(id)
	if err != nil {
		return false, err
	}
	o, held, err := d.holding(t, self)
	return held && o.Open(), err
}

// restoreOffer puts back the offer file of task id as it was before a move that failed.
func (d Deps) restoreOffer(id string, prev Offer, stored bool) error {
	if stored {
		return d.writeOffer(prev)
	}
	dir, err := d.offersPath()
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, id+offerSuffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove offer %q: %w", id, err)
	}
	return nil
}

// MovedFrom reports whether task id moved away from the session of session and socket.
func MovedFrom(d Deps, id, session, socket string) (bool, error) {
	o, err := d.readOffer(id)
	if errors.Is(err, registry.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return o.MovedFrom(session, socket), nil
}

// MovedFrom reports whether the task of o moved away from the session. socket can be empty.
// The receiver of a carried task that went back counts too.
func (o Offer) MovedFrom(session, socket string) bool {
	if o.ReceivedBy(session, socket) {
		return o.returned()
	}
	return slices.Contains(o.Former, session) || socket != "" && slices.Contains(o.FormerSockets, socket)
}

// RecordFailure notes that account ran out, which its session record forgets when it ends.
func RecordFailure(d Deps, account string) error {
	err := d.Reg.Journal(registry.Entry{Time: d.now(), Event: EventAccountFailed, Fields: map[string]string{fieldAccount: account}})
	if err != nil {
		return fmt.Errorf("journal %s: %w", EventAccountFailed, err)
	}
	return nil
}

// FailedAccounts returns the accounts that ran out in the last hour.
func FailedAccounts(d Deps) ([]string, error) {
	entries, err := d.Reg.Entries()
	if err != nil {
		return nil, fmt.Errorf("read journal: %w", err)
	}
	since := d.now().Add(-failureSpan)
	var out []string
	for _, e := range entries {
		if e.Event == EventAccountFailed && e.Time.After(since) {
			out = append(out, e.Fields[fieldAccount])
		}
	}
	return out, nil
}
