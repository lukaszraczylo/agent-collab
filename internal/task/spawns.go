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
	"slices"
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
	// spawnRate bounds the sessions of a clone that are started in spawnRateSpan.
	spawnRate     = 6
	spawnRateSpan = time.Hour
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
	moved   *move // set by MoveTask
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
	Started   string    `json:"started,omitempty"` // of the process of Socket
	Args      []string  `json:"args,omitempty"`
	Retired   bool      `json:"retired,omitempty"` // told to end
	Spent     bool      `json:"spent,omitempty"`   // ran out of usage, so it takes no place
}

// HandoffSpawn is Handoff with an offer with no receiver, for a session that the caller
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
		var held registry.Task
		if len(in.Scope) == 0 {
			if held, err = d.carryable(in.ID, self); err != nil {
				return err
			}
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
		if len(in.Scope) == 0 {
			offer, out, err = d.carry(held, Offer{
				From: self.SessionID, FromLabel: self.Label, Socket: self.Socket,
				ToLabel: label, Brief: in.brief(held, self), Spawn: rec.Token,
			})
			if err == nil {
				if err = d.journalSpawn(in.ID); err != nil {
					_, cerr := d.closeOffer(offer, OfferLost)
					err = errors.Join(err, cerr)
				}
			}
			if err != nil {
				return errors.Join(err, d.removeSpawn(rec.Token))
			}
			spawn = Spawn{Token: rec.Token, Account: account}
			return nil
		}
		out, err = d.startLocked(ctx, dir, repo, StartInput{ID: in.ID, Owner: label, Scope: want}, want)
		if err != nil {
			return errors.Join(err, d.removeSpawn(rec.Token))
		}
		offer = Offer{
			CreatedAt: d.now(), Task: in.ID, From: self.SessionID, FromLabel: self.Label,
			ToLabel: label, Brief: in.brief(out, self), Socket: self.Socket, State: OfferOffered, Spawn: rec.Token,
		}
		if err := d.publish(offer, out.Scope); err != nil {
			return errors.Join(err, d.removeSpawn(rec.Token))
		}
		if err := d.journalSpawn(in.ID); err != nil {
			_, cerr := d.closeOffer(offer, OfferLost)
			return errors.Join(err, cerr, d.removeSpawn(rec.Token))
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
		if err := d.journalSpawn(""); err != nil {
			return errors.Join(err, d.removeSpawn(rec.Token))
		}
		spawn = Spawn{Token: rec.Token, Account: account}
		return nil
	})
	if err != nil {
		return Spawn{}, err
	}
	return spawn, nil
}

// BindSpawn reports whether self is the session of the spawn token. The first session of the
// right account takes the token, and with it the open offer of the spawn.
func BindSpawn(ctx context.Context, d Deps, token string, self peers.Peer, proc Process) (bool, error) {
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
		rec.Started, rec.Args = proc.Started, trimArgs(proc.Args)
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

// AbortSpawn is CancelSpawn for a session that did not start. A moved task goes back to
// where it was, with the session that held it.
func AbortSpawn(ctx context.Context, d Deps, sp Spawn) error {
	if sp.moved == nil {
		return CancelSpawn(ctx, d, sp.Token)
	}
	return withLock(ctx, d.Reg, func() error {
		m := sp.moved
		o, err := d.readOffer(m.before.ID)
		if err != nil {
			return err
		}
		// A session that bound the offer did start.
		if o.Spawn != sp.Token || o.To != "" || !o.Open() {
			return d.removeSpawn(sp.Token)
		}
		t, err := d.Reg.Get(o.Task)
		if err != nil {
			return err
		}
		if t.State.Live() && t.Owner == o.ToLabel {
			t.Owner, t.Socket = m.before.Owner, m.before.Socket
			if err := d.Reg.Put(t); err != nil {
				return fmt.Errorf("store task %q: %w", t.ID, err)
			}
			if err := d.restoreOffer(t.ID, m.prev, m.stored); err != nil {
				return err
			}
		}
		return d.removeSpawn(sp.Token)
	})
}

// SetSpent records whether the spawned session of self ran out of usage. Another session is left as it is.
func SetSpent(ctx context.Context, d Deps, self peers.Peer, spent bool) error {
	return withLock(ctx, d.Reg, func() error {
		rec, err := d.spawnOf(self)
		if errors.Is(err, ErrKeep) || err == nil && rec.Spent == spent {
			return nil
		}
		if err != nil {
			return err
		}
		rec.Spent = spent
		return d.writeSpawn(rec)
	})
}

// SpawnedProcess reports whether one of pids is a session that collab started.
func SpawnedProcess(d Deps, pids []int) (bool, error) {
	tokens, err := d.spawnTokens()
	if err != nil {
		return false, err
	}
	for _, token := range tokens {
		// A record that cannot be read names no process; it still counts against the limit.
		rec, err := d.readSpawn(token)
		// A later process can reuse the pid of a session that ended.
		if err != nil || rec.Session == "" || !d.running(rec.Socket) {
			continue
		}
		if pid, ok := peers.PID(rec.Socket); ok && slices.Contains(pids, pid) {
			return true, nil
		}
	}
	return false, nil
}

func (d Deps) running(socket string) bool {
	if d.Running == nil {
		return peers.Running(socket)
	}
	return d.Running(socket)
}

// checkSpawnLimit applies the hourly cap, counts the spawned sessions that run or can still
// start, drops the records that are over, and returns the accounts of those not yet bound.
func (d Deps) checkSpawnLimit() (pending []string, err error) {
	if err := d.checkSpawnRate(); err != nil {
		return nil, err
	}
	tokens, err := d.spawnTokens()
	if err != nil {
		return nil, err
	}
	live := 0
	for _, token := range tokens {
		rec, err := d.readSpawn(token)
		var over, counts bool
		switch {
		case err != nil:
			// It can stand for a running session, so only its age ends it.
			age, serr := d.spawnFileAge(token)
			if serr != nil {
				return nil, errors.Join(err, serr)
			}
			over = age > spawnKept
			counts = !over
		case rec.Session != "":
			over = !d.running(rec.Socket)
			counts = !over && !rec.Spent
		default:
			age := d.now().Sub(rec.CreatedAt)
			over = age > spawnKept
			if counts = age <= acceptWindow; counts {
				pending = append(pending, rec.Account)
			}
		}
		if counts {
			live++
		}
		if over {
			if err := d.removeSpawn(token); err != nil {
				return nil, err
			}
		}
	}
	if live >= maxSpawned {
		return nil, fmt.Errorf("%w: %d spawned sessions", ErrSpawnLimit, live)
	}
	return pending, nil
}

// checkSpawnRate counts in the journal, which keeps the spawns that already ended.
func (d Deps) checkSpawnRate() error {
	entries, err := d.Reg.Entries()
	if err != nil {
		return fmt.Errorf("read journal: %w", err)
	}
	since := d.now().Add(-spawnRateSpan)
	n := 0
	for _, e := range entries {
		if e.Event == EventSpawned && e.Time.After(since) {
			n++
		}
	}
	if n >= spawnRate {
		return fmt.Errorf("%w: %d spawns in the last %s", ErrRateLimited, n, spawnRateSpan)
	}
	return nil
}

// journalSpawn stamps the entry with d.now, the clock that the spawn cap reads.
func (d Deps) journalSpawn(id string) error {
	if err := d.Reg.Journal(registry.Entry{Time: d.now(), Event: EventSpawned, Task: id}); err != nil {
		return fmt.Errorf("journal %s: %w", EventSpawned, err)
	}
	return nil
}

// spawnTokens lists the spawn records.
func (d Deps) spawnTokens() ([]string, error) {
	dir, err := d.spawnsPath()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var tokens []string
	for _, e := range entries {
		if token, ok := strings.CutSuffix(e.Name(), offerSuffix); ok && spawnTokenRe.MatchString(token) {
			tokens = append(tokens, token)
		}
	}
	return tokens, nil
}

// spawnFileAge is the age of a record whose content does not give one.
func (d Deps) spawnFileAge(token string) (time.Duration, error) {
	dir, err := d.spawnsPath()
	if err != nil {
		return 0, err
	}
	info, err := os.Lstat(filepath.Join(dir, token+offerSuffix))
	if err != nil {
		return 0, fmt.Errorf("read spawn: %w", err)
	}
	return d.now().Sub(info.ModTime()), nil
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
