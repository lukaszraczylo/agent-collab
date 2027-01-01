package task

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// Journal fields written by Amend next to FieldScope.
const (
	FieldAdded   = "added"
	FieldRemoved = "removed"

	statusPrefixLen = 3 // "XY " before each path of git status --porcelain
)

// Sentinel errors of Amend; callers match them with errors.Is.
var (
	ErrScopeInUse = errors.New("the branch already changes paths under the prefix")
	ErrScopeEmpty = errors.New("a task needs at least one scope prefix")
	ErrNotInScope = errors.New("prefix is not in the task scope")
	ErrProtected  = errors.New("protected path")
)

// AmendInput names a live task and the prefixes to add to and remove from its scope.
type AmendInput struct {
	ID     string
	Add    []string
	Remove []string
	// AllowProtected approves changes to protected paths; with no Add and no Remove it only approves.
	AllowProtected bool
}

func (in AmendInput) approveOnly() bool {
	return in.AllowProtected && len(in.Add) == 0 && len(in.Remove) == 0
}

// Amend widens or narrows the scope of a task that its worker still edits. Lean: Collab.Policy.amend_add_disjoint, amend_rm_keeps_changed.
func Amend(ctx context.Context, d Deps, dir string, in AmendInput) (registry.Task, error) {
	if err := registry.ValidID(in.ID); err != nil {
		return registry.Task{}, err
	}
	if len(in.Add) == 0 && len(in.Remove) == 0 && !in.AllowProtected {
		return registry.Task{}, errors.New("nothing to change: name a prefix to add or remove, or pass --allow-protected")
	}
	add, err := normalizeOptional(in.Add)
	if err != nil {
		return registry.Task{}, err
	}
	remove, err := normalizeOptional(in.Remove)
	if err != nil {
		return registry.Task{}, err
	}
	var out registry.Task
	err = withLock(ctx, d.Reg, func() error {
		var err error
		out, err = d.amendLocked(ctx, dir, in, add, remove)
		return err
	})
	return out, err
}

func (d Deps) amendLocked(ctx context.Context, dir string, in AmendInput, add, remove []string) (registry.Task, error) {
	id := in.ID
	tasks, err := d.Reg.List()
	if err != nil {
		return registry.Task{}, fmt.Errorf("list tasks: %w", err)
	}
	t, err := d.Reg.Get(id)
	if err != nil {
		return registry.Task{}, err
	}
	if err := requireAmendable(t, in.approveOnly()); err != nil {
		return registry.Task{}, err
	}
	cfg, err := loadBaseConfig(ctx, d.Git, dir, t)
	if err != nil {
		return registry.Task{}, err
	}
	kept, err := d.removeFrom(ctx, t, remove)
	if err != nil {
		return registry.Task{}, err
	}
	added := uncovered(add, kept)
	if err := checkFree(otherTasks(tasks, id), "", added, cfg.Shared); err != nil {
		return registry.Task{}, err
	}
	if len(kept)+len(added) == 0 {
		return registry.Task{}, fmt.Errorf("%w: task %q would keep none; abandon it instead", ErrScopeEmpty, id)
	}
	approve := in.AllowProtected && !t.AllowProtected
	if !approve {
		if err := requireApproved(t, added, cfg.ProtectedPaths()); err != nil {
			return registry.Task{}, err
		}
	}
	if len(added) == 0 && len(remove) == 0 && !approve {
		return t, nil
	}
	t.Scope = append(kept, added...)
	t.AllowProtected = t.AllowProtected || in.AllowProtected
	if err := d.Reg.Put(t); err != nil {
		return registry.Task{}, fmt.Errorf("store task %q: %w", id, err)
	}
	if len(added) > 0 || len(remove) > 0 {
		if err := d.journal(EventScopeChanged, id, map[string]string{
			FieldAdded:   strings.Join(added, scopeSep),
			FieldRemoved: strings.Join(remove, scopeSep),
			FieldScope:   strings.Join(t.Scope, scopeSep),
		}); err != nil {
			return registry.Task{}, err
		}
	}
	if approve {
		if err := d.journal(EventProtectApproved, id, map[string]string{FieldOwner: t.Owner}); err != nil {
			return registry.Task{}, err
		}
	}
	return d.Reg.Get(id)
}

// requireApproved refuses a new prefix that overlaps a protected path while the task lacks approval.
func requireApproved(t registry.Task, added, protected []string) error {
	if t.AllowProtected {
		return nil
	}
	for _, a := range added {
		for _, p := range protected {
			if scope.Overlap(strings.ToLower(a), strings.ToLower(p)) {
				return fmt.Errorf("%w %s: needs coordinator approval: rerun with --allow-protected", ErrProtected, p)
			}
		}
	}
	return nil
}

// requireAmendable allows the states in which the worker still edits; the queue reads the scope of a queued task from its snapshot.
// An approval changes no scope, so it may reach a queued task.
func requireAmendable(t registry.Task, approveOnly bool) error {
	switch t.State {
	case registry.StateActive, registry.StateConflict, registry.StateRejected:
		return nil
	case registry.StateQueued:
		if approveOnly {
			return nil
		}
		return fmt.Errorf("%w: task %q is queued and the queue checks its scope from a snapshot; "+
			"run collab unsubmit %s, or wait for the landing", ErrState, t.ID, t.ID)
	default:
		return fmt.Errorf("%w: task %q is %s, expected active, conflict or rejected", ErrState, t.ID, t.State)
	}
}

// removeFrom returns the scope of t without the prefixes in remove, or an error when the removal is unsafe.
func (d Deps) removeFrom(ctx context.Context, t registry.Task, remove []string) ([]string, error) {
	kept := slices.Clone(t.Scope)
	if len(remove) == 0 {
		return kept, nil
	}
	for _, r := range remove {
		if !slices.Contains(t.Scope, r) {
			return nil, fmt.Errorf("%w: %q is not a prefix of task %q (scope: %s)", ErrNotInScope, r, t.ID, strings.Join(t.Scope, scopeSep))
		}
	}
	kept = slices.DeleteFunc(kept, func(s string) bool { return slices.Contains(remove, s) })
	if err := requireBase(t); err != nil {
		return nil, err
	}
	changed, err := gitx.DiffNames(ctx, d.Git, t.Worktree,
		t.Base+"..."+branchPrefix+t.Branch)
	if err != nil {
		return nil, fmt.Errorf("list changes of %s: %w", t.Branch, err)
	}
	pending, err := d.Git.Run(ctx, t.Worktree, "status", "--porcelain", "--untracked-files=all", "-z")
	if err != nil {
		return nil, fmt.Errorf("list uncommitted changes of %s: %w", t.Branch, err)
	}
	var used []string
	for _, p := range append(changed, statusPaths(pending)...) {
		if scope.Allowed(p, remove) {
			used = append(used, p)
		}
	}
	if len(used) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrScopeInUse, strings.Join(used, ", "))
	}
	return kept, nil
}

// statusPaths returns the paths in the output of git status --porcelain -z, with both sides of a rename or copy.
func statusPaths(out string) []string {
	entries := splitNUL(out)
	var paths []string
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < statusPrefixLen {
			continue
		}
		paths = append(paths, e[statusPrefixLen:])
		if strings.ContainsAny(e[:2], "RC") && i+1 < len(entries) {
			i++
			paths = append(paths, entries[i])
		}
	}
	return paths
}

func normalizeOptional(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	return normalizeScope(in)
}

// uncovered returns the distinct prefixes of want that the scope does not cover yet.
func uncovered(want, have []string) []string {
	var out []string
	for _, w := range want {
		if scope.Allowed(w, have, out) {
			continue
		}
		out = append(out, w)
	}
	return out
}

func otherTasks(tasks []registry.Task, id string) []registry.Task {
	out := make([]registry.Task, 0, len(tasks))
	for _, t := range tasks {
		if t.ID != id {
			out = append(out, t)
		}
	}
	return out
}
