package task

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// ErrLandRunning refuses a change to the task that a land run works on right now.
var ErrLandRunning = errors.New("the task is landing right now; try again when the landing finishes")

// Unsubmit takes a queued task out of the landing queue and makes it active again, so the
// worker can change it or submit it later, at the back of the queue. A land run lists the queue
// again after each task, so only the task that is landing right now is refused.
func Unsubmit(ctx context.Context, d Deps, dir string, id string) (out registry.Task, err error) {
	if err := registry.ValidID(id); err != nil {
		return registry.Task{}, err
	}
	landing, err := landingTask(ctx, d, dir)
	if err != nil {
		return registry.Task{}, err
	}
	if landing == id {
		return registry.Task{}, fmt.Errorf("task %q: %w", id, ErrLandRunning)
	}
	err = withLock(ctx, d.Reg, func() error {
		t, err := d.Reg.Get(id)
		if err != nil {
			return err
		}
		if t.State != registry.StateQueued {
			return fmt.Errorf("%w: task %q is %s, only a queued task can be unsubmitted", ErrState, id, t.State)
		}
		t.State, t.Detail = registry.StateActive, ""
		t.QueuedAt = time.Time{}
		if err := d.Reg.Put(t); err != nil {
			return fmt.Errorf("store task %q: %w", id, err)
		}
		if err := d.journal(EventUnsubmitted, id, nil); err != nil {
			return err
		}
		out = t
		return nil
	})
	return out, err
}
