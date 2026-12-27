package task

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Journal events of a spawn.
const (
	EventSpawned    = "spawned"
	EventSpawnBound = "spawn-bound"
)

const (
	spawnsDir     = "spawns"
	maxSpawnSize  = 4 << 10
	spawnTokenLen = 16
	maxSpawned    = 2
	// spawnKept is how long an unbound record can still mark a late session as spawned.
	spawnKept = 24 * time.Hour
	// spawnLabel names the owner of a task until its new session records itself.
	spawnLabel    = "spawn-"
	spawnLabelLen = 8
)

// Spawn errors; callers match them with errors.Is.
var (
	ErrSpawned    = errors.New("collab started this session, so it cannot spawn or hand work on")
	ErrSpawnLimit = errors.New("spawn limit reached")
	ErrNoAccount  = errors.New("no account can take a new session")
)

var spawnTokenRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Spawn is a session that the caller must start now.
type Spawn struct {
	Token   string
	Account string
}

// spawnRecord follows one spawned session. It is unbound until the session records itself.
type spawnRecord struct {
	CreatedAt time.Time `json:"created_at"`
	Token     string    `json:"token"`
	Account   string    `json:"account"`
	Task      string    `json:"task,omitempty"`
	Session   string    `json:"session,omitempty"`
	Socket    string    `json:"socket,omitempty"`
}

// HandoffSpawn creates a task and an offer with no receiver, for a session that the caller
// starts on the account that pick returns. pick gets the accounts of the spawns not yet bound.
func HandoffSpawn(ctx context.Context, d Deps, dir string, in HandoffInput, self peers.Peer, live []peers.Peer,
	pick func(pending []string) (string, bool),
) (Offer, registry.Task, Spawn, error) {
	fail := func(err error) (Offer, registry.Task, Spawn, error) { return Offer{}, registry.Task{}, Spawn{}, err }
	want, err := checkHandoff(in, self)
	if err != nil {
		return fail(err)
	}
	repo, err := gitx.Discover(ctx, d.Git, dir)
	if err != nil {
		return fail(fmt.Errorf("locate clone: %w", err))
	}
	var (
		offer Offer
		out   registry.Task
		spawn Spawn
	)
	err = withLock(ctx, d.Reg, func() error {
		if _, _, err := d.reapLocked(live); err != nil {
			return err
		}
		offers, _, err := d.scanOffers()
		if err != nil {
			return err
		}
		if err := d.checkSender(self, offers); err != nil {
			return err
		}
		pending, err := d.checkSpawnLimit()
		if err != nil {
			return err
		}
		account, ok := pick(pending)
		if !ok {
			return ErrNoAccount
		}
		rec, err := d.newSpawn(account, in.ID)
		if err != nil {
			return err
		}
		label := spawnLabel + rec.Token[:spawnLabelLen]
		out, err = d.startLocked(ctx, dir, repo, StartInput{ID: in.ID, Owner: label, Scope: want}, want)
		if err != nil {
			return errors.Join(err, d.removeSpawn(rec.Token))
		}
		offer = Offer{
			CreatedAt: d.now(), Task: in.ID, From: self.SessionID, FromLabel: self.Label,
			ToLabel: label, Brief: in.Brief, Socket: self.Socket, State: OfferOffered, Spawn: rec.Token,
		}
		if err := d.publish(offer, out.Scope); err != nil {
			return errors.Join(err, d.removeSpawn(rec.Token))
		}
		spawn = Spawn{Token: rec.Token, Account: account}
		return nil
	})
	if err != nil {
		return fail(err)
	}
	return offer, out, spawn, nil
}

// ReserveSpawn records a session without a task, which the caller starts on account.
func ReserveSpawn(ctx context.Context, d Deps, self peers.Peer, account string) (Spawn, error) {
	var spawn Spawn
	err := withLock(ctx, d.Reg, func() error {
		if self.Spawned {
			return ErrSpawned
		}
		if _, err := d.checkSpawnLimit(); err != nil {
			return err
		}
		rec, err := d.newSpawn(account, "")
		if err != nil {
			return err
		}
		spawn = Spawn{Token: rec.Token, Account: account}
		return d.journal(EventSpawned, "", nil)
	})
	if err != nil {
		return Spawn{}, err
	}
	return spawn, nil
}

// BindSpawn reports whether self is the session of the spawn token. The first session of the
// right account takes the token, and with it the open offer of the spawn.
func BindSpawn(ctx context.Context, d Deps, token string, self peers.Peer) (bool, error) {
	if !spawnTokenRe.MatchString(token) {
		return false, nil
	}
	var spawned bool
	err := withLock(ctx, d.Reg, func() error {
		rec, err := d.readSpawn(token)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		// The variable is inherited, so the account and then the process must match.
		if rec.Account != self.Account || rec.Session != "" && rec.Socket != self.Socket {
			return nil
		}
		spawned = true
		if rec.Session != "" {
			return nil
		}
		rec.Session, rec.Socket = self.SessionID, self.Socket
		if err := d.writeSpawn(rec); err != nil {
			return err
		}
		if rec.Task == "" {
			return nil
		}
		return d.bindOffer(rec, self)
	})
	return spawned, err
}

// bindOffer makes self the receiver of the offer of rec, when that offer can still be accepted.
func (d Deps) bindOffer(rec spawnRecord, self peers.Peer) error {
	o, err := d.readOffer(rec.Task)
	if errors.Is(err, registry.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if o.Spawn != rec.Token || o.To != "" || o.State != OfferOffered || d.now().Sub(o.CreatedAt) > acceptWindow {
		return nil
	}
	t, err := d.Reg.Get(o.Task)
	if err != nil {
		return err
	}
	if !t.State.Live() || t.Owner != o.ToLabel {
		return nil
	}
	before := t
	t.Owner = self.Label
	if err := d.Reg.Put(t); err != nil {
		return fmt.Errorf("store task %q: %w", t.ID, err)
	}
	o.To, o.ToLabel, o.ToSocket = self.SessionID, self.Label, self.Socket
	if err := d.writeOffer(o); err != nil {
		return errors.Join(err, d.Reg.Put(before))
	}
	return d.journalOffer(EventSpawnBound, o, t.Scope)
}

// CancelSpawn drops a spawn whose session did not start, and releases its task.
func CancelSpawn(ctx context.Context, d Deps, token string) error {
	return withLock(ctx, d.Reg, func() error {
		rec, err := d.readSpawn(token)
		if err != nil {
			return err
		}
		if rec.Task != "" {
			o, err := d.readOffer(rec.Task)
			if err == nil && o.Spawn == token && o.Open() {
				_, err = d.closeOffer(o, OfferLost)
			}
			if err != nil && !errors.Is(err, registry.ErrNotFound) {
				return err
			}
		}
		return d.removeSpawn(token)
	})
}

// checkSpawnLimit counts the spawned sessions that run or can still start, drops the records
// that are over, and returns the accounts of those not yet bound.
func (d Deps) checkSpawnLimit() (pending []string, err error) {
	dir, err := d.spawnsPath()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	running := d.Running
	if running == nil {
		running = peers.Running
	}
	live := 0
	for _, e := range entries {
		token, ok := strings.CutSuffix(e.Name(), offerSuffix)
		if !ok || !spawnTokenRe.MatchString(token) {
			continue
		}
		rec, err := d.readSpawn(token)
		if err != nil {
			return nil, err
		}
		age := d.now().Sub(rec.CreatedAt)
		over := age > spawnKept
		if rec.Session != "" {
			over = !running(rec.Socket)
		}
		switch {
		case over:
			if err := d.removeSpawn(token); err != nil {
				return nil, err
			}
		case rec.Session != "":
			live++
		case age <= acceptWindow:
			live++
			pending = append(pending, rec.Account)
		}
	}
	if live >= maxSpawned {
		return nil, fmt.Errorf("%w: %d spawned sessions", ErrSpawnLimit, live)
	}
	return pending, nil
}

func (d Deps) newSpawn(account, id string) (spawnRecord, error) {
	b := make([]byte, spawnTokenLen)
	if _, err := rand.Read(b); err != nil {
		return spawnRecord{}, fmt.Errorf("make a spawn token: %w", err)
	}
	rec := spawnRecord{CreatedAt: d.now(), Token: hex.EncodeToString(b), Account: account, Task: id}
	return rec, d.writeSpawn(rec)
}

func (d Deps) spawnsPath() (string, error) {
	if d.CommonDir == "" {
		return "", errors.New("spawns need the git common directory")
	}
	return filepath.Join(d.CommonDir, collabDirName, spawnsDir), nil
}

func (d Deps) readSpawn(token string) (spawnRecord, error) {
	dir, err := d.spawnsPath()
	if err != nil {
		return spawnRecord{}, err
	}
	path := filepath.Join(dir, token+offerSuffix)
	info, err := os.Lstat(path)
	if err != nil {
		return spawnRecord{}, fmt.Errorf("read spawn: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxSpawnSize {
		return spawnRecord{}, fmt.Errorf("invalid spawn record %q", path)
	}
	data, err := os.ReadFile(path) // #nosec G304 -- the name is a hex token
	if err != nil {
		return spawnRecord{}, fmt.Errorf("read spawn: %w", err)
	}
	var rec spawnRecord
	if json.Unmarshal(data, &rec) != nil || rec.Token != token {
		return spawnRecord{}, fmt.Errorf("invalid spawn record %q", path)
	}
	return rec, nil
}

func (d Deps) writeSpawn(rec spawnRecord) error {
	dir, err := d.spawnsPath()
	if err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode spawn: %w", err)
	}
	return writeFile(dir, rec.Token+offerSuffix, data)
}

func (d Deps) removeSpawn(token string) error {
	dir, err := d.spawnsPath()
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, token+offerSuffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove spawn record: %w", err)
	}
	return nil
}
