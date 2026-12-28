// Package peers stores one record for each live agent session of a repository.
package peers

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const (
	dirMode      = 0o700
	fileMode     = 0o600
	recordSuffix = ".json"
	socketSuffix = ".sock"
	tmpPattern   = ".tmp-*"
	// idleBeforeEligible is how long a session stays idle before it can get a handoff.
	idleBeforeEligible = 60 * time.Second
)

// Record fields reach the context of other sessions, so each one has a closed character set.
var (
	sessionIDRe   = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	labelRe       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	socketRe      = regexp.MustCompile(`^[A-Za-z0-9/_.-]+$`)
	unavailableRe = regexp.MustCompile(`^[a-z_]{1,40}$`)
)

// Peer is the record of one session.
type Peer struct {
	UpdatedAt   time.Time `json:"updated_at"`
	IdleSince   time.Time `json:"idle_since,omitzero"` // zero while the session works
	SessionID   string    `json:"session_id"`
	Label       string    `json:"label"`
	Socket      string    `json:"socket"`
	Unavailable string    `json:"unavailable,omitempty"` // StopFailure error, empty when usable
	Shown       string    `json:"shown,omitempty"`       // hash of the context last given to this session
	Account     string    `json:"account,omitempty"`     // configuration directory
	Away        bool      `json:"away,omitempty"`        // set by the user, kept across session starts
	Handoff     bool      `json:"handoff,omitempty"`     // the account opted in to handoff
	Spawned     bool      `json:"spawned,omitempty"`     // collab started the session
	Waiting     bool      `json:"waiting,omitempty"`     // background tasks or crons were pending at the last stop
	Used        bool      `json:"used,omitempty"`        // got a prompt or /clear
	Asked       bool      `json:"asked,omitempty"`       // told its coordinator about an idle close
}

// Eligible reports whether the session can get a handoff at now.
func (p Peer) Eligible(now time.Time) bool {
	return p.Handoff && !p.Away && p.Unavailable == "" &&
		!p.IdleSince.IsZero() && now.Sub(p.IdleSince) >= idleBeforeEligible
}

// Valid reports the first field that breaks its character set.
func (p Peer) Valid() error {
	if err := validID(p.SessionID); err != nil {
		return err
	}
	if !labelRe.MatchString(p.Label) {
		return fmt.Errorf("invalid peer label %q", p.Label)
	}
	if !filepath.IsAbs(p.Socket) || !strings.HasSuffix(p.Socket, socketSuffix) || !socketRe.MatchString(p.Socket) {
		return fmt.Errorf("invalid peer socket %q", p.Socket)
	}
	if p.Unavailable != "" && !unavailableRe.MatchString(p.Unavailable) {
		return fmt.Errorf("invalid peer failure %q", p.Unavailable)
	}
	if p.Account != "" && (!filepath.IsAbs(p.Account) || strings.ContainsFunc(p.Account, unicode.IsControl)) {
		return fmt.Errorf("invalid peer account %q", p.Account)
	}
	return nil
}

func validID(id string) error {
	if !sessionIDRe.MatchString(id) {
		return fmt.Errorf("invalid session id %q", id)
	}
	return nil
}

// Store keeps one file for each session. Each session writes only its own file, so it needs no lock.
type Store struct {
	alive func(Peer) bool
	dir   string
}

// NewStore returns the store under the git common directory.
func NewStore(commonDir string) *Store {
	return &Store{dir: filepath.Join(commonDir, "collab", "peers"), alive: func(p Peer) bool { return Running(p.Socket) }}
}

// PID returns the process id that names the socket file.
func PID(socket string) (int, bool) {
	pid, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(socket), socketSuffix))
	// kill(2) treats zero and negative ids as process groups.
	return pid, err == nil && pid > 0
}

// Running reports whether the process named by the socket file runs and the socket exists.
func Running(socket string) bool {
	pid, ok := PID(socket)
	if !ok {
		return false
	}
	// EPERM means that the process of another user runs.
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	info, err := os.Stat(socket)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

// Put writes the record atomically and removes other records that hold the same socket.
func (s *Store) Put(p Peer) error {
	if err := p.Valid(); err != nil {
		return err
	}
	if err := s.write(p); err != nil {
		return err
	}
	all, err := s.records()
	if err != nil {
		return err
	}
	for _, other := range all {
		if other.Socket == p.Socket && other.SessionID != p.SessionID {
			if err := s.Remove(other.SessionID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) write(p Peer) (err error) {
	data, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode peer %s: %w", p.SessionID, err)
	}
	if err = os.MkdirAll(s.dir, dirMode); err != nil {
		return fmt.Errorf("create %s: %w", s.dir, err)
	}
	tmp, err := os.CreateTemp(s.dir, tmpPattern)
	if err != nil {
		return fmt.Errorf("create temp in %s: %w", s.dir, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	_, werr := tmp.Write(data)
	if cerr := errors.Join(werr, tmp.Chmod(fileMode), tmp.Close()); cerr != nil {
		return fmt.Errorf("write %s: %w", tmp.Name(), cerr)
	}
	if err = os.Rename(tmp.Name(), s.path(p.SessionID)); err != nil {
		return fmt.Errorf("publish peer %s: %w", p.SessionID, err)
	}
	return nil
}

// Get returns the record of a session, and false when there is none.
// A record that cannot be decoded or is not valid is an error.
func (s *Store) Get(sessionID string) (Peer, bool, error) {
	if err := validID(sessionID); err != nil {
		return Peer{}, false, err
	}
	p, err := s.read(sessionID)
	if errors.Is(err, fs.ErrNotExist) {
		return Peer{}, false, nil
	}
	if err == nil {
		err = p.Valid()
	}
	if err != nil {
		return Peer{}, false, fmt.Errorf("peer %s: %w", sessionID, err)
	}
	return p, true, nil
}

// Remove deletes the record of a session. An absent record is not an error.
func (s *Store) Remove(sessionID string) error {
	if err := validID(sessionID); err != nil {
		return err
	}
	if err := os.Remove(s.path(sessionID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove peer %s: %w", sessionID, err)
	}
	return nil
}

// Live returns the valid records of running sessions, sorted by label.
// It deletes the records of sessions that do not run and skips records that are not valid.
func (s *Store) Live() ([]Peer, error) {
	all, err := s.records()
	if err != nil {
		return nil, err
	}
	var live []Peer
	for _, p := range all {
		if p.Valid() != nil {
			continue
		}
		if !s.alive(p) {
			if err := s.Remove(p.SessionID); err != nil {
				return nil, err
			}
			continue
		}
		live = append(live, p)
	}
	slices.SortFunc(live, byLabel)
	return live, nil
}

func byLabel(a, b Peer) int {
	return cmp.Or(cmp.Compare(a.Label, b.Label), cmp.Compare(a.SessionID, b.SessionID))
}

// records reads each record file. It skips files that cannot be read or decoded, or that name another session.
func (s *Store) records() ([]Peer, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", s.dir, err)
	}
	var out []Peer
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), recordSuffix)
		if !ok || !e.Type().IsRegular() || validID(id) != nil {
			continue
		}
		p, err := s.read(id)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, errBadRecord) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

var errBadRecord = errors.New("bad peer record")

// read decodes a record and rejects one that names another session.
func (s *Store) read(sessionID string) (Peer, error) {
	info, err := os.Lstat(s.path(sessionID))
	if err != nil {
		return Peer{}, fmt.Errorf("read peer: %w", err)
	}
	// Opening a FIFO blocks, and a symlink can point to one.
	if !info.Mode().IsRegular() {
		return Peer{}, fmt.Errorf("%w: not a regular file", errBadRecord)
	}
	data, err := os.ReadFile(s.path(sessionID)) // #nosec G304 -- validID admits no path separator
	if err != nil {
		return Peer{}, fmt.Errorf("read peer: %w", err)
	}
	var p Peer
	if err := json.Unmarshal(data, &p); err != nil {
		return Peer{}, fmt.Errorf("%w: %w", errBadRecord, err)
	}
	if p.SessionID != sessionID {
		return Peer{}, fmt.Errorf("%w: session id does not match the file name", errBadRecord)
	}
	return p, nil
}

func (s *Store) path(sessionID string) string {
	return filepath.Join(s.dir, sessionID+recordSuffix)
}
