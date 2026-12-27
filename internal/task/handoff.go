package task

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Journal events of an offer.
const (
	EventHandoffOffered   = "handoff-offered"
	EventHandoffAccepted  = "handoff-accepted"
	EventHandoffDeclined  = "handoff-declined"
	EventHandoffExpired   = "handoff-expired"
	EventHandoffLost      = "handoff-lost"
	EventHandoffWithdrawn = "handoff-withdrawn"
)

const (
	fieldFrom        = "from"
	fieldFromSession = "from_session"
	fieldTo          = "to"
	fieldToSession   = "to_session"

	acceptWindow  = 5 * time.Minute
	offerRateSpan = time.Hour
)

// Handoff errors; callers match them with errors.Is.
var (
	ErrNoPeer      = errors.New("no peer can take a handoff")
	ErrNotYours    = errors.New("the offer is for another session")
	ErrExpired     = errors.New("the offer expired")
	ErrOnward      = errors.New("this session works on a handoff and cannot hand work on")
	ErrRateLimited = errors.New("handoff limit reached")
)

// HandoffInput is the task that a session offers to a peer. Without a scope it names a task
// that the session holds, which the receiver carries on.
type HandoffInput struct {
	ID    string
	Brief string
	Scope []string
	// Gates names extra gates that the offered task asks for.
	Gates []string
	// NoBrief tells the receiver to ask the sender instead of reading a brief.
	NoBrief bool
}

const noBrief = "No brief. Ask the sender at uds:%s with SendMessage, " +
	"and read git status and git log %s..HEAD in the worktree.\n"

// brief returns the text of the offer of t.
func (in HandoffInput) brief(t registry.Task, self peers.Peer) string {
	if in.NoBrief {
		return fmt.Sprintf(noBrief, self.Socket, t.Base)
	}
	return in.Brief
}

// Handoff offers a task to the longest idle eligible peer: a new one, or without a scope one
// that self holds. A new task reserves its scope until the receiver declines or the offer is reaped.
func Handoff(ctx context.Context, d Deps, dir string, in HandoffInput, self peers.Peer, live []peers.Peer) (Offer, registry.Task, error) {
	want, err := checkHandoff(in, self)
	if err != nil {
		return Offer{}, registry.Task{}, err
	}
	repo, err := gitx.Discover(ctx, d.Git, dir)
	if err != nil {
		return Offer{}, registry.Task{}, fmt.Errorf("locate clone: %w", err)
	}
	var (
		offer Offer
		out   registry.Task
	)
	err = withLock(ctx, d.Reg, func() error {
		// Reap reports invalid offer files; they do not block a handoff.
		if _, _, err := d.reapLocked(live); err != nil {
			return err
		}
		limits, err := d.limits(ctx, dir)
		if err != nil {
			return err
		}
		to, err := d.pickReceiver(self, live, limits.MaxOffersPerHour)
		if err != nil {
			return err
		}
		if len(in.Scope) == 0 {
			t, err := d.carryable(in.ID, self)
			if err != nil {
				return err
			}
			if t, err = d.withGates(ctx, dir, t, in.Gates); err != nil {
				return err
			}
			offer, out, err = d.carry(t, Offer{
				From: self.SessionID, FromLabel: self.Label, Socket: self.Socket,
				To: to.SessionID, ToLabel: to.Label, ToSocket: to.Socket, Brief: in.brief(t, self),
			})
			return err
		}
		out, err = d.startLocked(ctx, dir, repo, StartInput{ID: in.ID, Owner: to.Label, Scope: want, Gates: in.Gates}, want)
		if err != nil {
			return err
		}
		offer = Offer{
			CreatedAt: d.now(), Task: in.ID, From: self.SessionID, FromLabel: self.Label,
			To: to.SessionID, ToLabel: to.Label, Brief: in.brief(out, self), Socket: self.Socket, ToSocket: to.Socket, State: OfferOffered,
		}
		return d.publish(offer, out.Scope)
	})
	if err != nil {
		return Offer{}, registry.Task{}, err
	}
	return offer, out, nil
}

// publish stores a new offer. A failure releases its task.
func (d Deps) publish(o Offer, scope []string) error {
	err := d.writeOffer(o)
	if err == nil {
		err = d.journalOffer(EventHandoffOffered, o, scope)
	}
	if err != nil {
		return errors.Join(err, d.release(o))
	}
	return nil
}

// checkSender applies the limits on the session that offers work.
func (d Deps) checkSender(self peers.Peer, offers []Offer, maxOffers int) error {
	if self.Spawned {
		return ErrSpawned
	}
	for _, o := range offers {
		if o.Open() && o.ReceivedBy(self.SessionID, self.Socket) {
			return ErrOnward
		}
	}
	return d.checkRate(self.SessionID, maxOffers)
}

func checkHandoff(in HandoffInput, self peers.Peer) ([]string, error) {
	if err := registry.ValidID(in.ID); err != nil {
		return nil, err
	}
	if !in.NoBrief && (len(in.Brief) == 0 || len(in.Brief) > maxBrief || !utf8.ValidString(in.Brief)) {
		return nil, fmt.Errorf("a brief needs 1 to %d bytes of UTF-8, got %d bytes", maxBrief, len(in.Brief))
	}
	if err := self.Valid(); err != nil {
		return nil, err
	}
	if len(in.Scope) == 0 {
		return nil, nil
	}
	return normalizeScope(in.Scope)
}

// pickReceiver applies the sender limits and returns the longest idle peer without an open offer.
func (d Deps) pickReceiver(self peers.Peer, live []peers.Peer, maxOffers int) (peers.Peer, error) {
	offers, _, err := d.scanOffers()
	if err != nil {
		return peers.Peer{}, err
	}
	busy := func(p peers.Peer) bool {
		return slices.ContainsFunc(offers, func(o Offer) bool { return o.Open() && o.ReceivedBy(p.SessionID, p.Socket) })
	}
	if err := d.checkSender(self, offers, maxOffers); err != nil {
		return peers.Peer{}, err
	}
	var best peers.Peer
	now := d.now()
	for _, p := range peers.Visible(self, live, d.Offload) {
		if p.SessionID == self.SessionID || busy(p) || !p.Eligible(now) || p.Valid() != nil {
			continue
		}
		if best.SessionID == "" || p.IdleSince.Before(best.IdleSince) {
			best = p
		}
	}
	if best.SessionID == "" {
		return peers.Peer{}, ErrNoPeer
	}
	return best, nil
}

// checkRate counts in the journal, because a reused task id overwrites its offer file.
func (d Deps) checkRate(session string, limit int) error {
	if limit == 0 {
		return nil
	}
	entries, err := d.Reg.Entries()
	if err != nil {
		return fmt.Errorf("read journal: %w", err)
	}
	since := d.now().Add(-offerRateSpan)
	n := 0
	for _, e := range entries {
		if e.Event == EventHandoffOffered && e.Fields[fieldFromSession] == session && e.Time.After(since) {
			n++
		}
	}
	if n >= limit {
		return fmt.Errorf("%w: %d offers in the last %s", ErrRateLimited, n, offerRateSpan)
	}
	return nil
}

// Accept takes an offer. Only its receiver can, within the accept window.
func Accept(ctx context.Context, d Deps, id string, self peers.Peer) (Offer, registry.Task, error) {
	var (
		offer Offer
		out   registry.Task
	)
	err := withLock(ctx, d.Reg, func() error {
		o, err := d.received(id, self)
		if err != nil {
			return err
		}
		switch {
		case o.State == OfferExpired, o.State == OfferOffered && d.now().Sub(o.CreatedAt) > acceptWindow:
			return fmt.Errorf("%w: task %q", ErrExpired, id)
		case o.State != OfferOffered:
			return fmt.Errorf("%w: the offer for task %q is %s", ErrState, id, o.State)
		}
		t, err := d.Reg.Get(id)
		if err != nil {
			return err
		}
		if !t.State.Live() || t.Owner != o.ToLabel {
			return fmt.Errorf("%w: task %q is no longer reserved for this offer", ErrState, id)
		}
		accepted := o
		accepted.State, accepted.AcceptedAt = OfferAccepted, d.now()
		if err := d.writeOffer(accepted); err != nil {
			return err
		}
		if err := d.journalOffer(EventHandoffAccepted, accepted, t.Scope); err != nil {
			// The offer goes back to offered, so the receiver can accept again.
			return errors.Join(err, d.writeOffer(o))
		}
		offer, out = accepted, t
		return nil
	})
	if err != nil {
		return Offer{}, registry.Task{}, err
	}
	return offer, out, nil
}

// Decline refuses or gives up an open offer and releases its task. Only its receiver can.
func Decline(ctx context.Context, d Deps, id string, self peers.Peer) (Offer, error) {
	var offer Offer
	err := withLock(ctx, d.Reg, func() error {
		o, err := d.received(id, self)
		if err != nil {
			return err
		}
		if !o.Open() {
			return fmt.Errorf("%w: the offer for task %q is %s", ErrState, id, o.State)
		}
		t, err := d.Reg.Get(id)
		if err != nil {
			return err
		}
		// A queued task stays queued, so a decline cannot release it.
		if !t.State.Live() || t.State == registry.StateQueued {
			return fmt.Errorf("%w: task %q is %s", ErrState, id, t.State)
		}
		offer, err = d.closeOffer(o, OfferDeclined)
		return err
	})
	if err != nil {
		return Offer{}, err
	}
	return offer, nil
}

// received reads the offer of task id and checks that self is its receiver.
func (d Deps) received(id string, self peers.Peer) (Offer, error) {
	if err := registry.ValidID(id); err != nil {
		return Offer{}, err
	}
	o, err := d.readOffer(id)
	if err != nil {
		return Offer{}, err
	}
	if !o.ReceivedBy(self.SessionID, self.Socket) {
		return Offer{}, fmt.Errorf("%w: task %q", ErrNotYours, id)
	}
	return o, nil
}

// Reap closes the open offers that expired, lost their receiver or are finished, and returns
// the offers this call closed. An error can come with closed offers.
func Reap(ctx context.Context, d Deps, live []peers.Peer) ([]Offer, error) {
	var (
		closed []Offer
		bad    error
	)
	err := withLock(ctx, d.Reg, func() error {
		var err error
		closed, bad, err = d.reapLocked(live)
		return err
	})
	return closed, errors.Join(bad, err)
}

// reapLocked returns the closed offers, the invalid offer files, and the failures to close.
func (d Deps) reapLocked(live []peers.Peer) (closed []Offer, bad, err error) {
	offers, bad, err := d.scanOffers()
	if err != nil {
		return nil, nil, err
	}
	usable, sockets := map[string]bool{}, map[string]bool{}
	for _, p := range live {
		usable[p.SessionID] = p.Unavailable == ""
		sockets[p.Socket] = p.Unavailable == ""
	}
	var failed []error
	for _, o := range offers {
		if !o.Open() {
			continue
		}
		// The list of a spawned receiver can be older than its record, so only time closes its offer.
		starting := o.Spawn != "" && o.State == OfferOffered && d.now().Sub(o.CreatedAt) <= acceptWindow
		// /clear gives the receiver a new session id on the same socket.
		cleared := sockets[o.ToSocket]
		state, err := d.verdict(o, !starting && !cleared && !usable[o.To])
		if err == nil && state != "" {
			var c Offer
			if c, err = d.closeOffer(o, state); err == nil {
				closed = append(closed, c)
			}
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("reap offer %q: %w", o.Task, err))
		}
	}
	return closed, bad, errors.Join(failed...)
}

// verdict returns the state that closes an open offer, or "" when it stays open.
func (d Deps) verdict(o Offer, gone bool) (OfferState, error) {
	t, err := d.Reg.Get(o.Task)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return OfferDone, nil
	case err != nil:
		return "", err
	// A carry or a return that stopped half way left the task with its sender.
	case o.Previous != "" && t.Owner == o.Previous:
		return OfferLost, nil
	// Another owner means the id was started or adopted again, so the offer no longer covers it.
	case !t.State.Live() || t.Owner != o.ToLabel:
		return OfferDone, nil
	// A queued task can bounce, so its offer stays open to release it then and tell the sender.
	case t.State == registry.StateQueued:
		return "", nil
	case o.State == OfferOffered && d.now().Sub(o.CreatedAt) > acceptWindow:
		return OfferExpired, nil
	case gone:
		return OfferLost, nil
	}
	return "", nil
}

// closeOffer releases or returns the task unless the offer is done, then stores and journals the state.
// The release comes first, so a failure leaves the offer open for the next reap.
func (d Deps) closeOffer(o Offer, state OfferState) (Offer, error) {
	event := map[OfferState]string{
		OfferDeclined: EventHandoffDeclined,
		OfferExpired:  EventHandoffExpired,
		OfferLost:     EventHandoffLost,
	}[state]
	var scope []string
	if event != "" {
		if err := d.release(o); err != nil {
			return Offer{}, err
		}
		t, err := d.Reg.Get(o.Task)
		if err != nil && !errors.Is(err, registry.ErrNotFound) {
			return Offer{}, err
		}
		scope = t.Scope
		if o.Previous != "" {
			o.giveBack()
		}
	}
	o.State, o.ClosedAt = state, d.now()
	if err := d.writeOffer(o); err != nil {
		return Offer{}, err
	}
	if event == "" {
		return o, nil
	}
	return o, d.journalOffer(event, o, scope)
}

// withdraw closes the open offer of an abandoned task, so its receiver gets an order to stop.
// The task is already abandoned, so a failure goes to Notify and does not fail the caller.
func (d Deps) withdraw(t registry.Task) {
	if d.CommonDir == "" {
		return
	}
	o, err := d.readOffer(t.ID)
	if errors.Is(err, registry.ErrNotFound) {
		return
	}
	if err != nil {
		d.notify(Offer{}, err)
		return
	}
	// The receiver that abandons its own task needs no order. A reap closes that offer as done.
	own := o.To != "" && (o.To == d.Caller || d.Caller == "" && d.CallerSocket != "" && o.ToSocket == d.CallerSocket)
	if !o.Open() || o.ToLabel != t.Owner || own {
		return
	}
	o.State, o.ClosedAt = OfferWithdrawn, d.now()
	// The receiver must stop even when the new state cannot be stored.
	if err := d.writeOffer(o); err != nil {
		d.notify(o, err)
		return
	}
	err = d.journalOffer(EventHandoffWithdrawn, o, t.Scope)
	// A session that did not start yet has nothing to stop.
	if o.To != "" || err != nil {
		d.notify(o, err)
	}
}

func (d Deps) notify(o Offer, err error) {
	if d.Notify != nil {
		d.Notify(o, err)
	}
}

// release abandons the offered task, or returns a carried one to its sender. A queued task
// stays queued; its worktree and branch always stay.
func (d Deps) release(o Offer) error {
	t, err := d.Reg.Get(o.Task)
	if errors.Is(err, registry.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !t.State.Live() || t.State == registry.StateQueued || t.Owner != o.ToLabel {
		return nil
	}
	if o.Previous != "" {
		t.Owner, t.Socket = o.Previous, o.Socket
	} else {
		t.State = registry.StateAbandoned
	}
	if err := d.Reg.Put(t); err != nil {
		return fmt.Errorf("store task %q: %w", t.ID, err)
	}
	if o.Previous != "" {
		return nil
	}
	return d.journal(EventAbandoned, t.ID, nil)
}

// journalOffer stamps the entry with d.now, the clock that the offer limit reads.
func (d Deps) journalOffer(event string, o Offer, scope []string) error {
	err := d.Reg.Journal(registry.Entry{Time: d.now(), Event: event, Task: o.Task, Fields: map[string]string{
		fieldFrom: o.FromLabel, fieldFromSession: o.From,
		fieldTo: o.ToLabel, fieldToSession: o.To,
		FieldScope: strings.Join(scope, scopeSep),
	}})
	if err != nil {
		return fmt.Errorf("journal %s: %w", event, err)
	}
	return nil
}
