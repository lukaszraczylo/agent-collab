package task

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Positions of QueueMove.
const (
	MoveFirst = "first"
	MoveLast  = "last"
	MoveAfter = "after"
)

// EventQueueMoved is the journal event of a reordered task.
const EventQueueMoved = "queue-moved"

// ErrMovePosition means the position is not first, last or after.
var ErrMovePosition = errors.New("position must be first, last or after <task>")

// landingTask returns the id of the task that a live land run works on, or "".
func landingTask(ctx context.Context, d Deps, dir string) (string, error) {
	repo, err := gitx.Discover(ctx, d.Git, dir)
	if err != nil {
		return "", fmt.Errorf("discover repository: %w", err)
	}
	cur, ok, err := queue.ReadCurrent(repo.CommonDir)
	if err != nil {
		return "", fmt.Errorf("read landing marker: %w", err)
	}
	if !ok || !cur.Alive() {
		return "", nil
	}
	return cur.Task, nil
}

// QueueMove puts a queued task at the front, at the back or behind another queued task, and
// returns the new queue order. It rewrites QueuedAt under the registry lock, so a running land
// run takes the task in the new place. The task that is landing right now cannot move.
func QueueMove(ctx context.Context, d Deps, dir, id, where, other string) (order []string, err error) {
	if err := registry.ValidID(id); err != nil {
		return nil, err
	}
	switch {
	case where != MoveFirst && where != MoveLast && where != MoveAfter:
		return nil, fmt.Errorf("%w: %q", ErrMovePosition, where)
	case where == MoveAfter && other == "":
		return nil, fmt.Errorf("%w: name the task to go after", ErrMovePosition)
	case where == MoveAfter && other == id:
		return nil, fmt.Errorf("task %q cannot go after itself", id)
	}
	landing, err := landingTask(ctx, d, dir)
	if err != nil {
		return nil, err
	}
	if landing == id {
		return nil, fmt.Errorf("task %q: %w", id, ErrLandRunning)
	}
	err = withLock(ctx, d.Reg, func() error {
		tasks, lerr := d.Reg.List()
		if lerr != nil {
			return fmt.Errorf("list tasks: %w", lerr)
		}
		queued := registry.Queued(tasks)
		from := indexOf(queued, id)
		if from < 0 {
			return notQueued(d.Reg, id)
		}
		if where == MoveAfter && indexOf(queued, other) < 0 {
			return notQueued(d.Reg, other)
		}
		next := reorder(queued, from, where, other)
		if err := d.restamp(queued, next); err != nil {
			return err
		}
		order = make([]string, len(next))
		for i, t := range next {
			order[i] = t.ID
		}
		pos := where
		if where == MoveAfter {
			pos += " " + other
		}
		return d.journal(EventQueueMoved, id, map[string]string{
			"position": pos, "from": strconv.Itoa(from + 1), "to": strconv.Itoa(slices.Index(order, id) + 1),
		})
	})
	return order, err
}

func indexOf(tasks []registry.Task, id string) int {
	return slices.IndexFunc(tasks, func(t registry.Task) bool { return t.ID == id })
}

// notQueued explains why id is not in the queue: unknown, or in another state.
func notQueued(reg registry.Registry, id string) error {
	t, err := reg.Get(id)
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: task %q is %s, only a queued task can move", ErrState, id, t.State)
}

// reorder returns queued with the task at from moved to where.
func reorder(queued []registry.Task, from int, where, other string) []registry.Task {
	moved := queued[from]
	rest := slices.Delete(slices.Clone(queued), from, from+1)
	at := 0
	switch where {
	case MoveLast:
		at = len(rest)
	case MoveAfter:
		at = indexOf(rest, other) + 1
	}
	return slices.Insert(rest, at, moved)
}

// restamp gives the tasks of next the QueuedAt values that the queue held, in order, so only the
// moved tasks change. Equal values step by a nanosecond, because an equal pair would sort by id.
func (d Deps) restamp(queued, next []registry.Task) error {
	var prev time.Time
	for i, t := range next {
		at := queued[i].QueuedAt
		if i > 0 && !at.After(prev) {
			at = prev.Add(time.Nanosecond)
		}
		prev = at
		if t.QueuedAt.Equal(at) {
			continue
		}
		t.QueuedAt = at
		if err := d.Reg.Put(t); err != nil {
			return fmt.Errorf("store task %q: %w", t.ID, err)
		}
	}
	return nil
}
