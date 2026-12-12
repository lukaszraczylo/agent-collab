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
	// markerDir is the fixed place of the marker, under collab/. It is also the old landing root.
	markerDir   = "land"
	currentFile = "current.json"
	currentTmp  = currentFile + ".tmp"
	currentMode = 0o600
)

// Current is the marker of the landing in progress, stored at <common>/collab/land/current.json.
type Current struct {
	Started time.Time `json:"started"`
	Task    string    `json:"task"`
	Phase   string    `json:"phase"`
	// PID is the land process; a marker whose process is gone is stale.
	PID int `json:"pid"`
}

// CurrentPath returns the marker path for a repository common dir.
func CurrentPath(commonDir string) string {
	return filepath.Join(commonDir, collabDir, markerDir, currentFile)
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
}

func (l *lander) newMarker() *marker {
	return &marker{dir: filepath.Join(l.commonDir, collabDir, markerDir)}
}

// begin starts the marker for a task.
func (m *marker) begin(task string) {
	m.task, m.started = task, time.Now().UTC()
}

// phase records the phase of the current task. The write is atomic, so a reader never sees half a file.
func (m *marker) phase(phase string) error {
	if m == nil || m.task == "" {
		return nil
	}
	data, err := json.Marshal(Current{Task: m.task, Phase: phase, Started: m.started, PID: os.Getpid()})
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
