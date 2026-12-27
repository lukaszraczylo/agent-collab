package task

import (
	"errors"
	"fmt"
	"slices"

	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// carryable returns the task of id when self holds it and can offer it.
func (d Deps) carryable(id string, self peers.Peer) (registry.Task, error) {
	t, err := d.Reg.Get(id)
	if err != nil {
		return registry.Task{}, err
	}
	if t.State == registry.StateQueued {
		return registry.Task{}, fmt.Errorf("%w: task %q is queued; run collab unsubmit %s first", ErrState, id, id)
	}
	o, held, err := d.holding(t, self)
	switch {
	case err != nil:
		return registry.Task{}, err
	case !held:
		return registry.Task{}, fmt.Errorf("%w: task %q is %s and not held by this session", ErrState, id, t.State)
	// An open offer that self holds is one that self received.
	case o.Open():
		return registry.Task{}, ErrOnward
	}
	return t, nil
}

// carry offers the held task t with o. The offer is stored first, so that a stop between
// the two writes leaves the task with its sender, where a reap closes the offer.
func (d Deps) carry(t registry.Task, o Offer) (Offer, registry.Task, error) {
	prev, err := d.readOffer(t.ID)
	if err != nil && !errors.Is(err, registry.ErrNotFound) {
		return Offer{}, registry.Task{}, err
	}
	stored := err == nil
	o.CreatedAt, o.Task, o.State, o.Previous = d.now(), t.ID, OfferOffered, t.Owner
	o.Former = append(without(prev.Former, o.From), o.From)
	o.FormerSockets = append(without(prev.FormerSockets, o.Socket), o.Socket)
	o.Returned = without(prev.Returned, o.From)
	before := t
	t.Owner, t.Socket = o.ToLabel, ""
	if err := d.writeOffer(o); err != nil {
		return Offer{}, registry.Task{}, err
	}
	if err := d.Reg.Put(t); err != nil {
		return Offer{}, registry.Task{}, errors.Join(fmt.Errorf("store task %q: %w", t.ID, err), d.restoreOffer(t.ID, prev, stored))
	}
	if err := d.journalOffer(EventHandoffOffered, o, t.Scope); err != nil {
		return Offer{}, registry.Task{}, errors.Join(err, d.Reg.Put(before), d.restoreOffer(t.ID, prev, stored))
	}
	return o, t, nil
}

// requireHolder refuses a caller that the task moved away from, because another session works on it.
func (d Deps) requireHolder(id string) error {
	if d.CommonDir == "" || d.Caller == "" && d.CallerSocket == "" {
		return nil
	}
	o, err := d.readOffer(id)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return nil
	case err != nil:
		return err
	case o.MovedFrom(d.Caller, d.CallerSocket):
		return fmt.Errorf("%w: task %q moved to another session", ErrState, id)
	}
	return nil
}

// without returns a copy of list that does not hold v.
func without(list []string, v string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(s string) bool { return s == v })
}
