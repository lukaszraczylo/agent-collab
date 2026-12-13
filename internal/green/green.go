// Package green stores green records: proof that the gates passed on one tree, base tip and gate list.
package green

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Phases that gates run in; they reach the gates as COLLAB_PHASE.
const (
	PhaseLand   = "land"
	PhaseVerify = "verify"
	PhaseAhead  = "verify-ahead"
)

// EventVerified is the journal event of a successful collab verify.
const EventVerified = "verified"

// Environment variables every gate sees.
const (
	EnvPhase   = "COLLAB_PHASE"
	EnvTask    = "COLLAB_TASK"
	EnvBaseTip = "COLLAB_BASE_TIP"
	EnvHead    = "COLLAB_HEAD"
)

// MaxAge is how long a record lives; it matches the ratchet cache in internal/leftover.
const MaxAge = 7 * 24 * time.Hour

const (
	collabDir  = "collab"
	greenDir   = "green"
	keySep     = "-"
	gatesSep   = "\n"
	gatesLen   = 16
	dirMode    = 0o750
	fileMode   = 0o600
	tmpPattern = ".record-*.tmp"
	hexDigits  = "0123456789abcdef"
	keyFields  = 3
)

// Reasons that a lookup found no record for a key.
const (
	MissNoRecord     = "no-record"     // no record for this tree
	MissBaseMoved    = "base-moved"    // a record for the tree, built on another base tip
	MissGatesChanged = "gates-changed" // a record for the tree and base tip, with another gate list
)

// ErrInvalidKey means a key field is empty or not lower-case hex, so it cannot name a file.
var ErrInvalidKey = errors.New("invalid green key")

// Key names one green run: the tree the gates ran on, the base tip that tree was built on, and the gate list.
type Key struct {
	Tree    string
	BaseTip string
	Gates   string
}

// Record is the body of a record file.
type Record struct {
	At    time.Time `json:"at"`
	Task  string    `json:"task"`
	Head  string    `json:"head"`
	Phase string    `json:"phase"`
}

// GatesHash returns the first 16 hex characters of the sha256 of the gates joined by newlines.
func GatesHash(gates []string) string {
	sum := sha256.Sum256([]byte(strings.Join(gates, gatesSep)))
	return hex.EncodeToString(sum[:])[:gatesLen]
}

// GateEnv returns the variables that every gate gets.
func GateEnv(phase, task, baseTip, head string) []string {
	return []string{EnvPhase + "=" + phase, EnvTask + "=" + task, EnvBaseTip + "=" + baseTip, EnvHead + "=" + head}
}

// name returns the record file name, or ErrInvalidKey.
func (k Key) name() (string, error) {
	parts := [keyFields]string{k.Tree, k.BaseTip, k.Gates}
	for _, p := range parts {
		if p == "" || strings.Trim(p, hexDigits) != "" {
			return "", fmt.Errorf("%w: %q must be lower-case hex", ErrInvalidKey, p)
		}
	}
	return strings.Join(parts[:], keySep), nil
}

// Store is the record directory of one repository, <common dir>/collab/green.
type Store struct{ dir string }

// Open returns the store under a git common dir. It creates nothing until the first Write.
func Open(commonDir string) Store {
	return Store{dir: filepath.Join(commonDir, collabDir, greenDir)}
}

// Has reports whether a record with exactly this key exists.
func (s Store) Has(k Key) (bool, error) {
	name, err := k.name()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(filepath.Join(s.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat green record: %w", err)
	}
	return true, nil
}

// MissReason says why Has(k) is false: the closest record in the store decides. It returns
// MissNoRecord when nothing matches, so call it only after a miss.
func (s Store) MissReason(k Key) (string, error) {
	if _, err := k.name(); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return MissNoRecord, nil
	}
	if err != nil {
		return "", fmt.Errorf("list green records: %w", err)
	}
	reason := MissNoRecord
	for _, e := range entries {
		parts := strings.Split(e.Name(), keySep)
		if len(parts) != keyFields || parts[0] != k.Tree {
			continue
		}
		if parts[1] == k.BaseTip {
			return MissGatesChanged, nil
		}
		reason = MissBaseMoved
	}
	return reason, nil
}

// Read returns the record of a key. The bool is false when none exists.
func (s Store) Read(k Key) (Record, bool, error) {
	name, err := k.name()
	if err != nil {
		return Record{}, false, err
	}
	path := filepath.Join(s.dir, name)
	data, err := os.ReadFile(path) // #nosec G304 -- name() admits only hex and separators
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return Record{}, false, fmt.Errorf("parse %s: %w", path, err)
	}
	return r, true, nil
}

// Write stores a record atomically. Call it only after the gates passed on k.
func (s Store) Write(k Key, r Record) (err error) {
	name, err := k.name()
	if err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encode green record: %w", err)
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
	if err = os.Rename(tmp.Name(), filepath.Join(s.dir, name)); err != nil {
		return fmt.Errorf("publish green record: %w", err)
	}
	return nil
}

// Prune removes files older than MaxAge. A stale file only costs disk, so a failed removal is not an error.
func (s Store) Prune(now time.Time) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-MaxAge)
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if info, err := e.Info(); err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(s.dir, e.Name()))
	}
}
