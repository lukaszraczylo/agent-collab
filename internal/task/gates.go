package task

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	// EventGatesAdded records the extra gates that a task asks for after its start.
	EventGatesAdded = "gates-added"
	fieldGates      = "gates"
)

// withGates returns t with names added to its extra gates. An unknown name is an error.
func (d Deps) withGates(ctx context.Context, dir string, t registry.Task, names []string) (registry.Task, error) {
	if len(names) == 0 {
		return t, nil
	}
	cfg, err := loadBaseConfig(ctx, d.Git, dir, t)
	if err != nil {
		return registry.Task{}, err
	}
	gates, err := cfg.SelectGates(append(slices.Clone(t.Gates), names...), nil)
	if err != nil {
		return registry.Task{}, err
	}
	t.Gates = gates
	return t, nil
}

// AddGates asks for more extra gates for a task that its worker still edits.
func AddGates(ctx context.Context, d Deps, dir, id string, names []string) (registry.Task, error) {
	if err := registry.ValidID(id); err != nil {
		return registry.Task{}, err
	}
	if len(names) == 0 {
		return registry.Task{}, errors.New("name at least one extra gate")
	}
	var out registry.Task
	err := withLock(ctx, d.Reg, func() error {
		t, err := d.Reg.Get(id)
		if err != nil {
			return err
		}
		if err := requireAmendable(t, false); err != nil {
			return err
		}
		if out, err = d.withGates(ctx, dir, t, names); err != nil {
			return err
		}
		if err := d.Reg.Put(out); err != nil {
			return fmt.Errorf("store task %q: %w", id, err)
		}
		return d.journal(EventGatesAdded, id, map[string]string{fieldGates: strings.Join(out.Gates, scopeSep)})
	})
	if err != nil {
		return registry.Task{}, err
	}
	return out, nil
}
