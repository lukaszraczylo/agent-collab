package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Landing phases, in the order a task passes through them.
const (
	PhaseRebase      = "rebase"
	PhaseChecks      = "checks"
	PhaseGates       = "gates"
	PhaseFastForward = "fast-forward"
)

const (
	currentFile = "landing.json"
	currentTmp  = currentFile + ".tmp"
	currentMode = 0o600
)

// Current is the marker of the landing in progress, stored at <common>/collab/landing.json.
type Current struct {
	Started time.Time `json:"started"`
	Task    string    `json:"task"`
	Phase   string    `json:"phase"`
	// Head is the rebased head the task will land at, once the rebase and regeneration have made it.
	Head string `json:"head,omitempty"`
	// PID is the land process; a marker whose process is gone is stale.
	PID int `json:"pid"`
}

// CurrentPath returns the marker path for a repository common dir.
func CurrentPath(commonDir string) string {
	return filepath.Join(commonDir, collabDir, currentFile)
}

// Alive reports whether the process that wrote the marker still runs.
func (c Current) Alive() bool {
	if c.PID <= 0 {
		return false
	}
	err := syscall.Kill(c.PID, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ReadCurrent reads the landing marker. The bool is false when no marker exists.
func ReadCurrent(commonDir string) (Current, bool, error) {
	path := CurrentPath(commonDir)
	data, err := os.ReadFile(path) // #nosec G304 -- fixed name under the collab state dir
	if errors.Is(err, fs.ErrNotExist) {
		return Current{}, false, nil
	}
	if err != nil {
		return Current{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	var c Current
	if err := json.Unmarshal(data, &c); err != nil {
		return Current{}, false, fmt.Errorf("parse %s: %w", path, err)
	}
	return c, true, nil
}

// marker writes the landing marker of one run.
type marker struct {
	started time.Time
	dir     string
	task    string
	head    string
	current string
}

func (l *lander) newMarker() *marker {
	return &marker{dir: filepath.Join(l.commonDir, collabDir)}
}

// begin starts the marker for a task.
func (m *marker) begin(task string) {
	m.task, m.started, m.head, m.current = task, time.Now().UTC(), "", ""
}

// phase records the phase of the current task.
func (m *marker) phase(phase string) error {
	if m == nil || m.task == "" {
		return nil
	}
	m.current = phase
	return m.write()
}

// setHead records the head the task will land at, so verify --ahead can build on it.
func (m *marker) setHead(head string) error {
	if m == nil || m.task == "" {
		return nil
	}
	m.head = head
	return m.write()
}

// write stores the marker. The write is atomic, so a reader never sees half a file.
func (m *marker) write() error {
	data, err := json.Marshal(Current{Task: m.task, Phase: m.current, Started: m.started, PID: os.Getpid(), Head: m.head})
	if err != nil {
		return fmt.Errorf("encode landing marker: %w", err)
	}
	if err := os.MkdirAll(m.dir, dirMode); err != nil {
		return fmt.Errorf("create %s: %w", m.dir, err)
	}
	tmp := filepath.Join(m.dir, currentTmp)
	if err := os.WriteFile(tmp, data, currentMode); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, filepath.Join(m.dir, currentFile)); err != nil {
		return fmt.Errorf("publish landing marker: %w", err)
	}
	return nil
}

// clear removes the marker; a missing file is fine.
func (m *marker) clear() error {
	if m == nil {
		return nil
	}
	m.task = ""
	path := filepath.Join(m.dir, currentFile)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", path, err)
	}
	return nil
}
