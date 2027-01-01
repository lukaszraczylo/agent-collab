package task

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	// maxArgsKept keeps a spawn record under its size limit; a prefix of argv is enough.
	maxArgsKept = 1024
	argsEnd     = "--"
)

// ErrKeep means a session must not be ended; the wrapping message says why.
var ErrKeep = errors.New("the session stays")

// Process identifies the process of a spawned session, so that a reused pid is not taken for it.
type Process struct {
	Started string   // start time as ps prints it
	Args    []string // argv up to the prompt
}

// Matches reports whether now is the same process as p.
func (p Process) Matches(now Process) bool {
	return p.Started != "" && len(p.Args) > 0 && p.Started == now.Started &&
		len(now.Args) >= len(p.Args) && slices.Equal(p.Args, now.Args[:len(p.Args)])
}

// trimArgs drops the prompt and what does not fit in a record.
func trimArgs(args []string) []string {
	size := 0
	for i, a := range args {
		size += len(a)
		if a == argsEnd || size > maxArgsKept {
			return args[:i]
		}
	}
	return args
}

// Finished reports whether collab started the session of self and its work ended.
func Finished(d Deps, self peers.Peer) (bool, error) {
	rec, err := d.spawnOf(self)
	if err == nil {
		err = d.finished(rec, self, false)
	}
	if errors.Is(err, ErrKeep) {
		return false, nil
	}
	return err == nil, err
}

// Idle returns the offer of the unfinished work of a spawned session that only an idle close ends.
func Idle(d Deps, self peers.Peer) (Offer, bool, error) {
	rec, err := d.spawnOf(self)
	if err == nil {
		err = d.finished(rec, self, false)
		if err == nil {
			return Offer{}, false, nil
		}
		if errors.Is(err, ErrKeep) {
			err = d.finished(rec, self, true)
		}
	}
	if errors.Is(err, ErrKeep) {
		return Offer{}, false, nil
	}
	if err != nil {
		return Offer{}, false, err
	}
	held, err := d.held(rec, self)
	if err != nil || len(held) == 0 {
		return Offer{}, false, err
	}
	return held[0], true, nil
}

// held returns the open offers to self whose task it still has to work on.
func (d Deps) held(rec spawnRecord, self peers.Peer) ([]Offer, error) {
	offers, bad, err := d.scanOffers()
	if err != nil || bad != nil {
		return nil, errors.Join(err, bad)
	}
	tasks, err := d.Reg.List()
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	var out []Offer
	for _, o := range offers {
		to := o.ReceivedBy(self.SessionID, self.Socket) || o.Spawn == rec.Token
		if to && o.Open() && slices.ContainsFunc(tasks, func(t registry.Task) bool {
			return t.ID == o.Task && t.Owner == o.ToLabel && unfinished(t)
		}) {
			out = append(out, o)
		}
	}
	return out, nil
}

// Retire ends a finished spawned session, once. With idle it also ends one that holds only
// offered work, and first releases that work. current reads the record of the session and check
// compares its process with the one of the spawn record; both run under the registry lock.
func Retire(ctx context.Context, d Deps, current func() (peers.Peer, error),
	check func(peers.Peer, Process) error, end func(peers.Peer) error, idle bool,
) error {
	return withLock(ctx, d.Reg, func() error {
		self, err := current()
		if err != nil {
			return err
		}
		rec, err := d.spawnOf(self)
		if err != nil {
			return err
		}
		if rec.Retired {
			return fmt.Errorf("%w: it was already told to end", ErrKeep)
		}
		if err := d.finished(rec, self, idle); err != nil {
			return err
		}
		if err := check(self, Process{Started: rec.Started, Args: rec.Args}); err != nil {
			return err
		}
		if idle {
			held, err := d.held(rec, self)
			if err != nil {
				return err
			}
			for _, o := range held {
				if _, err := d.closeOffer(o, OfferLost); err != nil {
					return fmt.Errorf("release task %q: %w", o.Task, err)
				}
			}
		}
		// Marked before the signal, so that a failed signal is not repeated.
		rec.Retired = true
		if err := d.writeSpawn(rec); err != nil {
			return err
		}
		return end(self)
	})
}

// spawnOf returns the newest record of the running spawned process of self.
func (d Deps) spawnOf(self peers.Peer) (spawnRecord, error) {
	none := fmt.Errorf("%w: collab did not start it", ErrKeep)
	if !self.Spawned || !d.running(self.Socket) {
		return spawnRecord{}, none
	}
	tokens, err := d.spawnTokens()
	if err != nil {
		return spawnRecord{}, err
	}
	var found spawnRecord
	for _, token := range tokens {
		rec, err := d.readSpawn(token)
		if err == nil && rec.Session != "" && rec.Socket == self.Socket && !rec.CreatedAt.Before(found.CreatedAt) {
			found = rec
		}
	}
	if found.Token == "" {
		return spawnRecord{}, none
	}
	return found, nil
}

// finished returns an ErrKeep error while the session of rec still has work, or a user. It
// matches the socket too, because /clear gives the same process a new session id. A session
// that ran out cannot work, so the offers that it sent do not keep it. With idle, unfinished
// offered work does not keep it either; a queued task and a task of its own still do.
func (d Deps) finished(rec spawnRecord, self peers.Peer, idle bool) error {
	offers, bad, err := d.scanOffers()
	if err != nil || bad != nil {
		return errors.Join(err, bad)
	}
	tasks, err := d.Reg.List()
	if err != nil {
		return fmt.Errorf("list tasks: %w", err)
	}
	first := peers.Label(rec.Account, rec.Session)
	mine := func(t registry.Task) bool {
		return t.Owner == self.Label || t.Owner == first || t.Socket != "" && t.Socket == self.Socket
	}
	hadTask := rec.Task != "" || slices.ContainsFunc(tasks, mine)
	offered := map[string]bool{}
	for _, o := range offers {
		to := o.ReceivedBy(self.SessionID, self.Socket) || o.Spawn == rec.Token
		hadTask = hadTask || to
		offered[o.Task] = offered[o.Task] || to && o.Open()
		if err := keptBy(o, to, idle, rec, self, tasks); err != nil {
			return err
		}
	}
	// A session without a task got no prompt from collab, so a prompt means that a user works in it.
	if self.Used && !hadTask {
		return fmt.Errorf("%w: its user is using it", ErrKeep)
	}
	for _, t := range tasks {
		lapsed := idle && unfinished(t) && offered[t.ID]
		if pending(t, rec) && mine(t) && !lapsed {
			return fmt.Errorf("%w: it owns task %q", ErrKeep, t.ID)
		}
	}
	return nil
}

// keptBy returns an ErrKeep error when the open offer o keeps the session. to reports whether
// o is offered to it.
func keptBy(o Offer, to, idle bool, rec spawnRecord, self peers.Peer, tasks []registry.Task) error {
	if !o.Open() {
		return nil
	}
	sent := o.From == self.SessionID || o.Socket == self.Socket && o.From == rec.Session
	if sent && !rec.Spent && !o.MovedFrom(o.From, o.Socket) {
		return fmt.Errorf("%w: its offer of task %q is open", ErrKeep, o.Task)
	}
	if !to {
		return nil
	}
	i := slices.IndexFunc(tasks, func(t registry.Task) bool { return t.ID == o.Task })
	if i >= 0 && pending(tasks[i], rec) && tasks[i].Owner == o.ToLabel && (!idle || !unfinished(tasks[i])) {
		return fmt.Errorf("%w: task %q is offered to it", ErrKeep, o.Task)
	}
	return nil
}

// pending reports whether t keeps the session of rec. A queued task can bounce back to it,
// unless it ran out.
func pending(t registry.Task, rec spawnRecord) bool {
	return unfinished(t) || !rec.Spent && t.State == registry.StateQueued
}

// unfinished reports whether a session still has to work on t.
func unfinished(t registry.Task) bool { return t.State.Live() && t.State != registry.StateQueued }
