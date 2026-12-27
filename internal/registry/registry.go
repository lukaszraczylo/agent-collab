// Package registry stores task records and the journal shared by every worktree of a clone.
//
// Locking uses flock, so the package supports macOS and Linux only.
package registry

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

const (
	branchPrefix = "agent/"
	maxIDLen     = 63
)

// ErrNotFound means no task has the requested id.
var ErrNotFound = errors.New("task not found")

// ErrBusy means a non-waiting lock request found the lock held.
var ErrBusy = errors.New("lock is held")

// ErrInvalidID means an id does not match the allowed pattern.
var ErrInvalidID = errors.New("invalid task id")

// ErrCorrupt means a stored record does not match the file that holds it.
var ErrCorrupt = errors.New("corrupt record")

// ErrNewerFormat means a record was written by a newer collab than this one.
var ErrNewerFormat = errors.New("record written by a newer collab; upgrade collab")

// FormatVersion is the version of the task and journal record format that this build writes.
const FormatVersion = 1

// gatedVersion marks a task with extra gates, so that a build that cannot run them refuses it.
const gatedVersion = 2

// State is the lifecycle stage of a task.
type State string

// Task states.
const (
	StateActive    State = "active"
	StateQueued    State = "queued"
	StateConflict  State = "conflict"
	StateRejected  State = "rejected"
	StateLanded    State = "landed"
	StateAbandoned State = "abandoned"
)

// Live reports whether a task in this state still holds its scope.
func (s State) Live() bool {
	switch s {
	case StateActive, StateQueued, StateConflict, StateRejected:
		return true
	case StateLanded, StateAbandoned:
		return false
	}
	return false
}

// Supersede records an intentional removal of lines that another task landed.
type Supersede struct {
	Commit string `json:"commit"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Task is one unit of agent work with its own worktree and branch.
type Task struct {
	ID           string    `json:"id"`
	Branch       string    `json:"branch"`
	BaseSHA      string    `json:"base_sha"`
	Base         string    `json:"base"` // base branch, fixed at start
	Owner        string    `json:"owner"`
	Socket       string    `json:"socket,omitempty"` // of the session that started it and owns it
	Worktree     string    `json:"worktree"`
	State        State     `json:"state"`
	Detail       string    `json:"detail,omitempty"` // why the task is in conflict or rejected state
	SubmittedSHA string    `json:"submitted_sha,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	QueuedAt     time.Time `json:"queued_at,omitzero"` // zero unless queued
	Scope        []string  `json:"scope"`
	Gates        []string  `json:"gates,omitempty"` // extra gates requested for the task
	// Supersedes and Version come last to minimise pointer bytes.
	Supersedes []Supersede `json:"supersedes,omitempty"`
	Version    int         `json:"version"`
	// AllowProtected lets the task change a protected path (config protect: and .collab.yaml).
	// The coordinator sets it at start or with scope add; land journals every protected landing.
	AllowProtected bool `json:"allow_protected,omitempty"`
}

// Entry is one journal line.
type Entry struct {
	Time    time.Time         `json:"time"`
	Fields  map[string]string `json:"fields,omitempty"`
	Event   string            `json:"event"`
	Task    string            `json:"task,omitempty"`
	Version int               `json:"v,omitempty"`
}

// Unreadable is a task file that Scan could not decode.
type Unreadable struct {
	Err  error
	Path string
}

// Registry is the task store. Implementations must be safe across processes.
type Registry interface {
	// Lock takes the exclusive lock for read-modify-write of tasks.
	Lock(ctx context.Context) (unlock func() error, err error)
	// LandLock takes the lock that serialises landings; with wait false it returns ErrBusy when held.
	LandLock(ctx context.Context, wait bool) (unlock func() error, err error)
	// Get returns the task with id, or ErrNotFound.
	Get(id string) (Task, error)
	// Put stores t atomically, setting UpdatedAt and, when zero, CreatedAt.
	Put(t Task) error
	// List returns every task sorted by ID. It fails on the first task file that it cannot decode.
	List() ([]Task, error)
	// Scan returns every readable task sorted by ID, and the task files that it could not decode.
	Scan() ([]Task, []Unreadable, error)
	// Journal appends e, setting Time when zero.
	Journal(e Entry) error
	// Entries returns the journal in append order.
	Entries() ([]Entry, error)
}

// ValidID checks id against ^[a-z0-9][a-z0-9._-]{0,62}$.
func ValidID(id string) error {
	if id == "" || len(id) > maxIDLen {
		return fmt.Errorf("%w: %q must be 1 to %d characters", ErrInvalidID, id, maxIDLen)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		alnum := c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if alnum || i > 0 && (c == '.' || c == '_' || c == '-') {
			continue
		}
		return fmt.Errorf("%w: %q must match ^[a-z0-9][a-z0-9._-]{0,%d}$", ErrInvalidID, id, maxIDLen-1)
	}
	return nil
}

// PinnedBase returns the base branch that the live tasks share, "" when no task is live.
func PinnedBase(tasks []Task) string {
	for _, t := range tasks {
		if t.State.Live() && t.Base != "" {
			return t.Base
		}
	}
	return ""
}

// BranchFor returns the task branch name for id.
func BranchFor(id string) string {
	return branchPrefix + id
}

// IDFromBranch extracts the task id from an agent/<id> branch name.
func IDFromBranch(branch string) (string, bool) {
	id, ok := strings.CutPrefix(branch, branchPrefix)
	if !ok || ValidID(id) != nil {
		return "", false
	}
	return id, true
}

// Queued returns the queued tasks ordered by QueuedAt, then ID.
func Queued(tasks []Task) []Task {
	var out []Task
	for _, t := range tasks {
		if t.State == StateQueued {
			out = append(out, t)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].QueuedAt.Equal(out[j].QueuedAt) {
			return out[i].QueuedAt.Before(out[j].QueuedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Claims returns the scopes of live tasks other than exceptID.
func Claims(tasks []Task, exceptID string) []scope.Claim {
	var out []scope.Claim
	for _, t := range tasks {
		if t.ID == exceptID || !t.State.Live() {
			continue
		}
		out = append(out, scope.Claim{Owner: t.ID, Prefixes: append([]string(nil), t.Scope...)})
	}
	return out
}
