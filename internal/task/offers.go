package task

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	offersDir     = "offers"
	offerSuffix   = ".json"
	offerTmp      = ".tmp-*"
	offerDirMode  = 0o700
	offerFileMode = 0o600
	maxBrief      = 8000
	// maxOfferSize leaves room for two briefs in which JSON escapes every byte.
	maxOfferSize = 128 << 10
)

// ErrBadOffer means an offer file does not hold a valid offer for the task it is named after.
var ErrBadOffer = errors.New("invalid offer file")

// OfferState is the lifecycle stage of an offer.
type OfferState string

// Offer states. An offered or accepted offer is open.
const (
	OfferOffered  OfferState = "offered"
	OfferAccepted OfferState = "accepted"
	OfferDeclined OfferState = "declined"
	OfferExpired  OfferState = "expired"
	OfferLost     OfferState = "lost"
	OfferDone     OfferState = "done"
	// OfferWithdrawn means that another session or a terminal abandoned the task.
	OfferWithdrawn OfferState = "withdrawn"
)

// Offer hands one task from a session to another.
type Offer struct {
	CreatedAt  time.Time `json:"created_at"`
	AcceptedAt time.Time `json:"accepted_at,omitzero"`
	ClosedAt   time.Time `json:"closed_at,omitzero"` // zero while the offer is open
	Task       string    `json:"task"`
	From       string    `json:"from"` // sender session id
	FromLabel  string    `json:"from_label"`
	To         string    `json:"to"` // receiver session id
	ToLabel    string    `json:"to_label"`
	Brief      string    `json:"brief"`
	Socket     string    `json:"socket"` // sender socket, where the receiver reports back
	// ToSocket identifies the receiver when its record cannot be read.
	ToSocket string `json:"to_socket,omitempty"`
	// Spawn is the token of the session that collab started for this offer. To stays empty
	// until that session records itself.
	Spawn string     `json:"spawn,omitempty"`
	State OfferState `json:"state"`
	// Original is the brief of the handoff, kept when a takeover replaces Brief.
	Original string `json:"original,omitempty"`
	// Previous is the owner of a carried task, which gets it back when the receiver does not take it.
	Previous string `json:"previous,omitempty"`
	// Former lists the sessions that the task moved away from.
	Former []string `json:"former,omitempty"`
	// FormerSockets finds a former holder again after /clear gave it a new session id.
	FormerSockets []string `json:"former_sockets,omitempty"`
	// Returned lists the Former sessions that gave a carried task back, which is not a move.
	Returned []string `json:"returned,omitempty"`
}

// Waiting reports whether a session can still accept o at now.
func (o Offer) Waiting(now time.Time) bool {
	return o.State == OfferOffered && now.Sub(o.CreatedAt) <= acceptWindow
}

// Open reports whether the offer still reserves its task for the receiver.
func (o Offer) Open() bool { return o.State == OfferOffered || o.State == OfferAccepted }

// valid applies the peer record character sets, because offer fields reach other sessions.
// The error never quotes the file content.
func (o Offer) valid() error {
	switch o.State {
	case OfferOffered, OfferAccepted, OfferDeclined, OfferExpired, OfferLost, OfferDone, OfferWithdrawn:
	default:
		return errors.New("unknown state")
	}
	receiver := o.To
	if receiver == "" && o.Spawn != "" && o.State != OfferAccepted {
		receiver = o.From // only its label is checked
	}
	for _, p := range []peers.Peer{
		{SessionID: o.From, Label: o.FromLabel, Socket: o.Socket},
		{SessionID: receiver, Label: o.ToLabel, Socket: o.Socket},
	} {
		if p.Valid() != nil {
			return errors.New("invalid session, label or socket")
		}
	}
	if o.Previous != "" && (peers.Peer{SessionID: o.From, Label: o.Previous, Socket: o.Socket}).Valid() != nil {
		return errors.New("invalid previous owner")
	}
	for _, id := range slices.Concat(o.Former, o.Returned) {
		if (peers.Peer{SessionID: id, Label: o.FromLabel, Socket: o.Socket}).Valid() != nil {
			return errors.New("invalid former session")
		}
	}
	for _, socket := range o.FormerSockets {
		if (peers.Peer{SessionID: o.From, Label: o.FromLabel, Socket: socket}).Valid() != nil {
			return errors.New("invalid former socket")
		}
	}
	if o.ToSocket != "" && (peers.Peer{SessionID: o.To, Label: o.ToLabel, Socket: o.ToSocket}).Valid() != nil {
		return errors.New("invalid receiver socket")
	}
	if len(o.Brief) == 0 || len(o.Brief) > maxBrief || len(o.Original) > maxBrief {
		return errors.New("invalid brief length")
	}
	return nil
}

// ReceivedBy reports whether the session is the receiver. The socket finds it after /clear,
// which gives it a new session id.
func (o Offer) ReceivedBy(session, socket string) bool {
	return session != "" && o.To == session || socket != "" && o.ToSocket == socket
}

// moves counts how often the task went to another session.
func (o Offer) moves() int {
	n := 0
	for _, id := range o.Former {
		if !slices.Contains(o.Returned, id) {
			n++
		}
	}
	return n
}

// giveBack records a carried task that returned to its sender: the receiver becomes a former holder.
func (o *Offer) giveBack() {
	o.Former, o.Returned = without(o.Former, o.From), without(o.Returned, o.From)
	o.FormerSockets = without(o.FormerSockets, o.Socket)
	if o.To != "" && !slices.Contains(o.Former, o.To) {
		o.Former, o.Returned = append(o.Former, o.To), append(o.Returned, o.To)
	}
	if o.ToSocket != "" && !slices.Contains(o.FormerSockets, o.ToSocket) {
		o.FormerSockets = append(o.FormerSockets, o.ToSocket)
	}
}

// returned reports whether a carried task went back to its sender.
func (o Offer) returned() bool {
	switch o.State {
	case OfferDeclined, OfferExpired, OfferLost:
		return o.Previous != ""
	}
	return false
}

// Released reports whether the offer of t was taken from its receiver, who must not edit the worktree.
func Released(d Deps, t registry.Task) (bool, error) {
	o, err := d.readOffer(t.ID)
	if errors.Is(err, registry.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch o.State {
	case OfferWithdrawn, OfferExpired, OfferLost:
		// A later task of the same id can have another owner.
		return o.ToLabel == t.Owner, nil
	}
	return false, nil
}

// dropOffer removes the offer of an earlier task of this id, which must not apply to a new one.
func (d Deps) dropOffer(id string) error {
	dir, err := d.offersPath()
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, id+offerSuffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the old offer of task %q: %w", id, err)
	}
	return nil
}

// TreesDir returns the directory that holds the task worktrees of repo, one for each task id.
func TreesDir(repo gitx.Repo) (string, error) {
	_, path, err := worktreePath(repo, "any")
	return filepath.Dir(path), err
}

// Offers returns every valid offer sorted by task id. It skips invalid files and returns
// them as an ErrBadOffer error beside the valid offers.
func Offers(d Deps) ([]Offer, error) {
	offers, bad, err := d.scanOffers()
	if err != nil {
		return nil, err
	}
	return offers, bad
}

func (d Deps) offersPath() (string, error) {
	if d.CommonDir == "" {
		return "", errors.New("offers need the git common directory")
	}
	return filepath.Join(d.CommonDir, collabDirName, offersDir), nil
}

// scanOffers returns the valid offers, the joined errors of the skipped files, and a listing error.
func (d Deps) scanOffers() (offers []Offer, bad, err error) {
	dir, err := d.offersPath()
	if err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var skipped []error
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), offerSuffix)
		if !ok || strings.HasPrefix(id, ".") {
			continue
		}
		o, err := d.readOffer(id)
		if err != nil {
			skipped = append(skipped, err)
			continue
		}
		offers = append(offers, o)
	}
	return offers, errors.Join(skipped...), nil
}

// readOffer returns the offer of a task, or registry.ErrNotFound when the task has none.
func (d Deps) readOffer(id string) (Offer, error) {
	dir, err := d.offersPath()
	if err != nil {
		return Offer{}, err
	}
	path := filepath.Join(dir, id+offerSuffix)
	bad := func(why string) (Offer, error) {
		return Offer{}, fmt.Errorf("%w: %q: %s", ErrBadOffer, path, why)
	}
	if registry.ValidID(id) != nil {
		return bad("the name is not a task id")
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Offer{}, fmt.Errorf("offer for task %q: %w", id, registry.ErrNotFound)
	}
	if err != nil {
		return Offer{}, fmt.Errorf("read offer: %w", err)
	}
	// Opening a FIFO blocks, and a symlink can point anywhere.
	if !info.Mode().IsRegular() || info.Size() > maxOfferSize {
		return bad("not a regular file of a valid size")
	}
	data, err := os.ReadFile(path) // #nosec G304 -- ValidID admits no path separator
	if err != nil {
		return bad("cannot be read")
	}
	var o Offer
	if json.Unmarshal(data, &o) != nil {
		return bad("does not parse")
	}
	if o.Task != id {
		return bad("names another task")
	}
	if err := o.valid(); err != nil {
		return bad(err.Error())
	}
	return o, nil
}

// writeOffer replaces the offer file of o.Task atomically.
func (d Deps) writeOffer(o Offer) error {
	dir, err := d.offersPath()
	if err != nil {
		return err
	}
	data, err := json.Marshal(o)
	if err != nil {
		return fmt.Errorf("encode offer %q: %w", o.Task, err)
	}
	return writeFile(dir, o.Task+offerSuffix, data)
}

// writeFile replaces dir/name atomically, readable by its owner only.
func writeFile(dir, name string, data []byte) (err error) {
	if err = os.MkdirAll(dir, offerDirMode); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, offerTmp)
	if err != nil {
		return fmt.Errorf("create temp in %s: %w", dir, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	_, werr := tmp.Write(data)
	if cerr := errors.Join(werr, tmp.Chmod(offerFileMode), tmp.Sync(), tmp.Close()); cerr != nil {
		return fmt.Errorf("write %s: %w", tmp.Name(), cerr)
	}
	if err = os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("publish %s: %w", name, err)
	}
	return nil
}
