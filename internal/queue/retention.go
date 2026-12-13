package queue

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// pruneState trims the gate logs and the rejected artifacts to the newest log_retention entries
// by modification time. The entries of a queued task and of the landing task stay.
func (l *lander) pruneState() error {
	if l.retention <= 0 {
		return nil
	}
	tasks, err := l.o.Reg.List()
	if err != nil {
		return fmt.Errorf("list tasks: %w", err)
	}
	keep := map[string]bool{}
	for _, t := range tasks {
		if t.State == registry.StateQueued {
			keep[t.ID] = true
		}
	}
	if cur, ok, err := ReadCurrent(l.commonDir); err == nil && ok {
		keep[cur.Task] = true
	}
	base := filepath.Join(l.commonDir, collabDir)
	return errors.Join(
		pruneDir(filepath.Join(base, logsDir), gateLogSuffix, l.retention, keep),
		pruneDir(filepath.Join(base, rejectedDir), "", l.retention, keep),
	)
}

// pruneDir removes the entries of dir beyond the newest n. An entry is named <task id><suffix>.
func pruneDir(dir, suffix string, n int, keep map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list %s: %w", dir, err)
	}
	type aged struct {
		at   time.Time
		name string
	}
	var list []aged
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		list = append(list, aged{at: info.ModTime(), name: e.Name()})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].at.After(list[j].at) })
	var errs []error
	for _, a := range list[min(n, len(list)):] {
		if keep[strings.TrimSuffix(a.name, suffix)] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, a.name)); err != nil {
			errs = append(errs, fmt.Errorf("prune %s: %w", a.name, err))
		}
	}
	return errors.Join(errs...)
}
