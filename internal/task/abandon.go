package task

import (
	"context"
	"errors"
	"fmt"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Abandon releases the scope of a live task. The worktree and branch stay for the operator.
// A queued task cannot be abandoned while a landing runs; Abandon then returns ErrLanding.
func Abandon(ctx context.Context, d Deps, _ string, id string) (out registry.Task, err error) {
	if err := registry.ValidID(id); err != nil {
		return registry.Task{}, err
	}
	unland, err := d.Reg.LandLock(ctx, false)
	landing := errors.Is(err, registry.ErrBusy)
	switch {
	case landing:
	case err != nil:
		return registry.Task{}, fmt.Errorf("lock landing: %w", err)
	default:
		defer func() {
			if uerr := unland(); uerr != nil {
				err = errors.Join(err, uerr)
			}
		}()
	}
	err = withLock(ctx, d.Reg, func() error {
		t, err := d.Reg.Get(id)
		if err != nil {
			return err
		}
		if !t.State.Live() {
			return fmt.Errorf("%w: task %q is %s, only a live task can be abandoned", ErrState, id, t.State)
		}
		if landing && t.State == registry.StateQueued {
			return ErrLanding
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
