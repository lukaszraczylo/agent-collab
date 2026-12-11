package task

import (
	"context"
	"fmt"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Abandon releases the scope of a live task. The worktree and branch stay for the operator.
func Abandon(ctx context.Context, d Deps, _ string, id string) (registry.Task, error) {
	if err := registry.ValidID(id); err != nil {
		return registry.Task{}, err
	}
	var out registry.Task
	err := withLock(ctx, d.Reg, func() error {
		t, err := d.Reg.Get(id)
		if err != nil {
			return err
		}
		if !t.State.Live() {
			return fmt.Errorf("%w: task %q is %s, only a live task can be abandoned", ErrState, id, t.State)
		}
		t.State = registry.StateAbandoned
		if err := d.Reg.Put(t); err != nil {
			return fmt.Errorf("store task %q: %w", id, err)
		}
		if err := d.journal(EventAbandoned, id, nil); err != nil {
			return err
		}
		out, err = d.Reg.Get(id)
		return err
	})
	return out, err
}
