package task

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// ErrLandRunning refuses an unsubmit while a land run holds the land lock.
var ErrLandRunning = errors.New("a landing is in progress; run unsubmit again when it finishes")

// Unsubmit takes a queued task out of the landing queue and makes it active again, so the
// worker can change it or submit it later, at the back of the queue.
func Unsubmit(ctx context.Context, d Deps, _ string, id string) (out registry.Task, err error) {
	if err := registry.ValidID(id); err != nil {
		return registry.Task{}, err
	}
	// A land run decides on queued tasks under this lock; the abandon rule applies here too.
	unland, err := d.Reg.LandLock(ctx, false)
	if errors.Is(err, registry.ErrBusy) {
		return registry.Task{}, fmt.Errorf("task %q: %w", id, ErrLandRunning)
	}
	if err != nil {
		return registry.Task{}, fmt.Errorf("lock landing: %w", err)
	}
	defer func() {
		if uerr := unland(); uerr != nil {
			err = errors.Join(err, uerr)
		}
	}()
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
