// Package radar finds conflicts between live task branches and the base before they are landed.
package radar

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/diffx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

const (
	headsPrefix    = "refs/heads/"
	exitConflict   = 1
	exitMissingRef = 1
	pathspecLit    = ":(top,literal)"

	// The merge status that merge-tree --stdin reports.
	statusClean    = "1"
	statusConflict = "0"
)

// Pair is two refs that conflict when merged. B is the base branch name when a task conflicts with the base.
type Pair struct {
	A, B  string
	Files []string
}

// Lag is how far a task has fallen behind the base.
type Lag struct {
	Task     string
	Behind   int // base commits since the task's merge base
	Touching int // of those, the commits that change a path under the task's scope
}

// Report is the result of one scan.
type Report struct {
	Pairs []Pair
	Lags  []Lag
}

type branch struct {
	id    string
	ref   string
	scope []string
}

// merge is the two sides of one in-memory merge.
type merge struct{ a, b string }

// Scan merges every live task branch with the base and with every other live task branch, in memory.
// It reads the object database only and never touches a worktree or an index.
func Scan(ctx context.Context, git gitx.Runner, dir, base string, tasks []registry.Task) (Report, error) {
	if base == "" || strings.HasPrefix(base, "-") {
		return Report{}, fmt.Errorf("radar: invalid base %q", base)
	}
	branches, err := liveBranches(ctx, git, dir, tasks)
	if err != nil {
		return Report{}, err
	}
	var merges []merge
	for i, a := range branches {
		merges = append(merges, merge{a.ref, base})
		for _, b := range branches[i+1:] {
			merges = append(merges, merge{a.ref, b.ref})
		}
	}
	conflictsOf := merger(ctx, git, dir, merges)
	var rep Report
	for i, a := range branches {
		files, err := conflictsOf(merge{a.ref, base})
		if err != nil {
			return Report{}, err
		}
		if len(files) > 0 {
			rep.Pairs = append(rep.Pairs, Pair{A: a.id, B: base, Files: files})
		}
		for _, b := range branches[i+1:] {
			files, err := conflictsOf(merge{a.ref, b.ref})
			if err != nil {
				return Report{}, err
			}
			if len(files) > 0 {
				rep.Pairs = append(rep.Pairs, Pair{A: a.id, B: b.id, Files: files})
			}
		}
		lag, err := lagOf(ctx, git, dir, base, a)
		if err != nil {
			return Report{}, err
		}
		if lag.Behind > 0 {
			rep.Lags = append(rep.Lags, lag)
		}
	}
	return rep, nil
}

// ScanRef merges one outside commit with the base and with every live task branch, in memory.
// A and B of each pair are label and the other side; B is the base branch name for the base.
func ScanRef(ctx context.Context, git gitx.Runner, dir, label, ref, base string, tasks []registry.Task) ([]Pair, error) {
	if base == "" || strings.HasPrefix(base, "-") || ref == "" || strings.HasPrefix(ref, "-") {
		return nil, fmt.Errorf("radar: invalid ref %q or base %q", ref, base)
	}
	branches, err := liveBranches(ctx, git, dir, tasks)
	if err != nil {
		return nil, err
	}
	var pairs []Pair
	others := []branch{{id: base, ref: base}}
	others = append(others, branches...)
	merges := make([]merge, len(others))
	for i, o := range others {
		merges[i] = merge{ref, o.ref}
	}
	conflictsOf := merger(ctx, git, dir, merges)
	for _, o := range others {
		files, err := conflictsOf(merge{ref, o.ref})
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			pairs = append(pairs, Pair{A: label, B: o.id, Files: files})
		}
	}
	return pairs, nil
}

// liveBranches returns the live tasks whose branch exists, sorted by id.
func liveBranches(ctx context.Context, git gitx.Runner, dir string, tasks []registry.Task) ([]branch, error) {
	var out []branch
	for _, t := range tasks {
		if !t.State.Live() {
			continue
		}
		name := t.Branch
		if name == "" {
			name = registry.BranchFor(t.ID)
		}
		out = append(out, branch{id: t.ID, ref: headsPrefix + name, scope: t.Scope})
	}
	out, err := existing(ctx, git, dir, out)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b branch) int { return strings.Compare(a.id, b.id) })
	return out, nil
}

// existing returns the branches whose ref exists.
func existing(ctx context.Context, git gitx.Runner, dir string, branches []branch) ([]branch, error) {
	// Without a pattern for-each-ref lists every ref.
	if len(branches) == 0 {
		return nil, nil
	}
	// The object type makes git read each object, so a ref to a missing one fails the listing.
	args := []string{"for-each-ref", "--format=%(refname) %(objecttype)"}
	for _, b := range branches {
		args = append(args, b.ref)
	}
	// A failed listing leaves every branch to show-ref, which names the broken ref.
	out, err := git.Run(ctx, dir, args...)
	if err != nil {
		out = ""
	}
	// A pattern also matches the refs below it, so only an exact name counts.
	listed := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		name, _, _ := strings.Cut(line, " ")
		listed[name] = true
	}
	var found []branch
	for _, b := range branches {
		ok := listed[b.ref]
		// show-ref decides for the rest: a case-insensitive file system finds a ref under another case.
		if !ok {
			var err error
			if ok, err = refExists(ctx, git, dir, b.ref); err != nil {
				return nil, err
			}
		}
		if ok {
			found = append(found, b)
		}
	}
	return found, nil
}

func refExists(ctx context.Context, git gitx.Runner, dir, ref string) (bool, error) {
	_, err := git.Run(ctx, dir, "show-ref", "--verify", "--quiet", ref)
	switch {
	case err == nil:
		return true, nil
	case gitx.ExitCode(err) == exitMissingRef:
		return false, nil
	default:
		return false, fmt.Errorf("radar: check %s: %w", ref, err)
	}
}

// merger returns a function that gives the conflicts of each listed merge. It asks git for all of
// them at once. It merges one by one when that fails, because git does not name the failed merge.
func merger(ctx context.Context, git gitx.Runner, dir string, merges []merge) func(merge) ([]string, error) {
	found := batch(ctx, git, dir, merges)
	return func(m merge) ([]string, error) {
		if files, ok := found[m]; ok {
			return files, nil
		}
		return conflicts(ctx, git, dir, m.a, m.b)
	}
}

// batch runs all merges in one git process. It returns nil when it cannot answer for every merge.
func batch(ctx context.Context, git gitx.Runner, dir string, merges []merge) map[merge][]string {
	in, ok := git.(gitx.InputRunner)
	if !ok || len(merges) < 2 {
		return nil
	}
	var input strings.Builder
	for _, m := range merges {
		// Spaces and newlines separate the refs of the input.
		if strings.ContainsAny(m.a+m.b, " \t\r\n\x00") {
			return nil
		}
		input.WriteString(m.a + " " + m.b + "\n")
	}
	out, err := in.RunInput(ctx, dir, input.String(), "merge-tree", "--stdin", "--write-tree", "--name-only", "--no-messages")
	if err != nil {
		return nil
	}
	// Each record is the status, the tree id, the conflicted paths and an empty item.
	items := strings.Split(out, "\x00")
	found := make(map[merge][]string, len(merges))
	for _, m := range merges {
		end := slices.Index(items, "")
		if end < 2 {
			return nil
		}
		switch status, files := items[0], items[2:end]; {
		case status == statusClean && len(files) == 0:
			found[m] = nil
		case status == statusConflict && len(files) > 0:
			found[m] = sorted(files)
		default:
			return nil
		}
		items = items[end+1:]
	}
	if len(items) != 1 || items[0] != "" {
		return nil
	}
	return found
}

// sorted returns a sorted copy of paths without duplicates.
func sorted(paths []string) []string {
	out := slices.Clone(paths)
	slices.Sort(out)
	return slices.Compact(out)
}

// conflicts returns the sorted paths that a merge of a and b cannot resolve, or nil for a clean merge.
func conflicts(ctx context.Context, git gitx.Runner, dir, a, b string) ([]string, error) {
	_, err := git.Run(ctx, dir, "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", a, b)
	if err == nil {
		return nil, nil
	}
	var ge *gitx.Error
	if !errors.As(err, &ge) || ge.Code != exitConflict {
		return nil, fmt.Errorf("radar: merge %s with %s: %w", a, b, err)
	}
	// The first item is the id of the merged tree; the conflicted paths follow.
	items := diffx.SplitNUL(ge.Stdout)
	if len(items) < 2 {
		return nil, fmt.Errorf("radar: merge %s with %s: conflict without a path list", a, b)
	}
	return sorted(items[1:]), nil
}

func lagOf(ctx context.Context, git gitx.Runner, dir, base string, b branch) (Lag, error) {
	mb, err := git.Run(ctx, dir, "merge-base", base, b.ref)
	if err != nil {
		return Lag{}, fmt.Errorf("radar: merge base of %s and %s: %w", base, b.ref, err)
	}
	span := mb + ".." + base
	behind, err := count(ctx, git, dir, "rev-list", "--count", span)
	if err != nil || behind == 0 {
		return Lag{Task: b.id}, err
	}
	lag := Lag{Task: b.id, Behind: behind}
	switch {
	case slices.Contains(b.scope, scope.Root):
		lag.Touching = behind
	case len(b.scope) > 0:
		args := []string{"rev-list", "--count", span, "--"}
		for _, p := range b.scope {
			args = append(args, pathspecLit+p)
		}
		if lag.Touching, err = count(ctx, git, dir, args...); err != nil {
			return Lag{}, err
		}
	}
	return lag, nil
}

func count(ctx context.Context, git gitx.Runner, dir string, args ...string) (int, error) {
	out, err := git.Run(ctx, dir, args...)
	if err != nil {
		return 0, fmt.Errorf("radar: %w", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("radar: count %q: %w", out, err)
	}
	return n, nil
}
