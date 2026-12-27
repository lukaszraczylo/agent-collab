package task

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/radar"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// Journal event and fields written by Intake.
const (
	EventIntakeAdopted = "intake-adopted"
	FieldRemote        = "remote"
	FieldBranch        = "branch"
)

const (
	lsRemoteFields = 2
	headsRefPrefix = "refs/heads/"
	intakeJoin     = ", "
	shortSHALen    = 8
)

// ErrNoPattern means intake has no branch pattern: none was given and the config has no intake rule.
var ErrNoPattern = errors.New("no branch pattern: pass --pattern or add an intake rule to the config")

// ErrNoRule means adoption was asked for and the config has no intake rule.
var ErrNoRule = errors.New("no intake rule in the config: --adopt only takes branches that a rule covers")

// ProposeInput names the branch whose scope Propose suggests. Remote, when set, makes Propose fetch it first.
type ProposeInput struct {
	Ref    string
	Remote string
}

// Proposal is a candidate scope for a branch.
// Blocked lists the changed paths that a live task holds down to the last path component.
type Proposal struct {
	Scope   []string
	Blocked []string
}

// Propose suggests the scope of a branch: the shortest prefix of each changed path that no live task clashes with.
func Propose(ctx context.Context, d Deps, dir string, in ProposeInput) (Proposal, error) {
	repo, err := gitx.Discover(ctx, d.Git, dir)
	if err != nil {
		return Proposal{}, fmt.Errorf("locate clone: %w", err)
	}
	tasks, err := d.Reg.List()
	if err != nil {
		return Proposal{}, fmt.Errorf("list tasks: %w", err)
	}
	base, cfg, err := d.resolveBase(ctx, dir, repo, tasks)
	if err != nil {
		return Proposal{}, err
	}
	ref := in.Ref
	if in.Remote != "" {
		if ref, err = d.fetchBranch(ctx, dir, in.Remote, in.Ref); err != nil {
			return Proposal{}, err
		}
	}
	ch, err := d.changeOf(ctx, dir, base, ref)
	if err != nil {
		return Proposal{}, err
	}
	return proposeScope(ch.paths, tasks, cfg), nil
}

// refChange is a commit with the paths it changes since its merge base with the base branch.
type refChange struct {
	sha   string
	paths []string
}

func (d Deps) changeOf(ctx context.Context, dir, base, ref string) (refChange, error) {
	sha, baseSHA, err := d.mergeBase(ctx, dir, ref, base)
	if err != nil {
		return refChange{}, err
	}
	out, err := d.Git.Run(ctx, dir, "diff", "--name-only", "--no-renames", "-z", baseSHA+".."+sha)
	if err != nil {
		return refChange{}, fmt.Errorf("list changes of %s: %w", ref, err)
	}
	return refChange{sha: sha, paths: splitNUL(out)}, nil
}

// proposeScope picks for each changed path the shortest prefix that clashes with no live claim, then drops
// the prefixes that another one covers. Shared and generated paths need no claim.
func proposeScope(paths []string, tasks []registry.Task, cfg *config.Config) Proposal {
	claims := registry.Claims(tasks, "")
	generated := cfg.GeneratedPaths()
	var prop Proposal
	for _, p := range paths {
		if scope.Allowed(p, cfg.Shared, generated) {
			continue
		}
		if prefix, ok := freePrefix(p, claims, cfg.Shared); ok {
			prop.Scope = append(prop.Scope, prefix)
		} else {
			prop.Blocked = append(prop.Blocked, p)
		}
	}
	slices.Sort(prop.Scope)
	all := slices.Compact(prop.Scope)
	prop.Scope = slices.DeleteFunc(slices.Clone(all), func(c string) bool {
		return slices.ContainsFunc(all, func(o string) bool { return o != c && scope.Covers(o, c) })
	})
	return prop
}

func freePrefix(p string, claims []scope.Claim, shared []string) (string, bool) {
	parts := strings.Split(p, "/")
	for n := 1; n <= len(parts); n++ {
		cand := strings.Join(parts[:n], "/")
		if len(scope.Clashes([]string{cand}, claims, shared)) == 0 {
			return cand, true
		}
	}
	return "", false
}

// IntakeInput selects the remote branches that Intake inspects or adopts.
type IntakeInput struct {
	Remote string
	// Pattern is a path.Match glob over branch names; empty means the patterns of the intake rules.
	Pattern string
	Owner   string
	// Adopt adopts the branches that an intake rule covers; without it Intake only reports.
	Adopt bool
}

// IntakeBranch is what Intake found for one remote branch. Skipped holds the reason when it left the branch alone.
type IntakeBranch struct {
	Remote     string
	Name       string
	SHA        string
	TaskID     string
	Skipped    string
	Configured []string
	Proposed   []string
	Blocked    []string
	Held       []string
	Protected  []string
	Conflicts  []radar.Pair
}

type remoteBranch struct {
	name, sha string
}

// Intake lists the remote branches that match a pattern with their proposed scope, the live tasks that hold
// their paths, and any protected path they touch. With Adopt it adopts the branches that an intake rule of
// the base config covers, at most the rule's max per run. It fetches branch objects and changes no ref.
func Intake(ctx context.Context, d Deps, dir string, in IntakeInput) ([]IntakeBranch, error) {
	if in.Remote == "" || strings.HasPrefix(in.Remote, "-") {
		return nil, fmt.Errorf("%w: remote %q", ErrBadRef, in.Remote)
	}
	repo, err := gitx.Discover(ctx, d.Git, dir)
	if err != nil {
		return nil, fmt.Errorf("locate clone: %w", err)
	}
	tasks, err := d.Reg.List()
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	base, cfg, err := d.resolveBase(ctx, dir, repo, tasks)
	if err != nil {
		return nil, err
	}
	if in.Adopt && len(cfg.Intake) == 0 {
		return nil, ErrNoRule
	}
	if in.Pattern == "" && len(cfg.Intake) == 0 {
		return nil, ErrNoPattern
	}
	if _, err := path.Match(in.Pattern, ""); err != nil {
		return nil, fmt.Errorf("invalid pattern %q: %w", in.Pattern, err)
	}
	run := intakeRun{d: d, dir: dir, base: base, cfg: cfg, tasks: tasks, in: in, used: map[int]int{}}
	entries, err := d.Reg.Entries()
	if err != nil {
		return nil, fmt.Errorf("read journal: %w", err)
	}
	run.adopted = adoptedCommits(entries)
	branches, err := d.remoteBranches(ctx, dir, in.Remote)
	if err != nil {
		return nil, err
	}
	var out []IntakeBranch
	for _, rb := range branches {
		ri := slices.IndexFunc(cfg.Intake, func(r config.IntakeRule) bool { return r.Matches(rb.name) })
		if !run.wants(rb.name, ri) {
			continue
		}
		out = append(out, run.branch(ctx, rb, ri))
	}
	return out, nil
}

type intakeRun struct {
	cfg     *config.Config
	adopted map[string]bool
	used    map[int]int
	dir     string
	base    string
	tasks   []registry.Task
	in      IntakeInput
	d       Deps
}

// wants reports whether the branch is in the run: the pattern filters, and adoption also needs a rule.
func (r *intakeRun) wants(name string, rule int) bool {
	if r.in.Pattern != "" {
		if ok, _ := path.Match(r.in.Pattern, name); !ok {
			return false
		}
	}
	return rule >= 0 || (!r.in.Adopt && r.in.Pattern != "")
}

func (r *intakeRun) branch(ctx context.Context, rb remoteBranch, rule int) IntakeBranch {
	ib := IntakeBranch{Remote: r.in.Remote, Name: rb.name, SHA: rb.sha}
	if rule >= 0 {
		ib.Configured = r.cfg.Intake[rule].Scope
	}
	switch {
	case r.adopted[rb.sha]:
		ib.Skipped = "already adopted at " + shortSHA(rb.sha)
		return ib
	case r.in.Adopt && r.used[rule] >= r.cfg.Intake[rule].Limit():
		ib.Skipped = fmt.Sprintf("the run adopted %d branch(es) under this rule already (max)", r.used[rule])
		return ib
	}
	sha, err := r.d.fetchBranch(ctx, r.dir, r.in.Remote, rb.name)
	if err != nil {
		ib.Skipped = err.Error()
		return ib
	}
	ib.SHA = sha
	ch, err := r.d.changeOf(ctx, r.dir, r.base, sha)
	if err != nil {
		ib.Skipped = err.Error()
		return ib
	}
	ib.Protected = overlapping(ch.paths, r.cfg.ProtectedPaths())
	if r.in.Adopt {
		r.adopt(ctx, &ib, ch, rule)
		return ib
	}
	r.report(ctx, &ib, ch)
	return ib
}

func (r *intakeRun) report(ctx context.Context, ib *IntakeBranch, ch refChange) {
	prop := proposeScope(ch.paths, r.tasks, r.cfg)
	ib.Proposed, ib.Blocked = prop.Scope, prop.Blocked
	ib.Held = heldPaths(ch.paths, r.tasks, r.cfg)
	pairs, err := radar.ScanRef(ctx, r.d.Git, r.dir, ib.Remote+"/"+ib.Name, ch.sha, r.base, r.tasks)
	if err != nil {
		ib.Skipped = err.Error()
		return
	}
	ib.Conflicts = pairs
}

func (r *intakeRun) adopt(ctx context.Context, ib *IntakeBranch, ch refChange, rule int) {
	allowed := r.cfg.Intake[rule].Scope
	if len(ib.Protected) > 0 {
		ib.Skipped = "changes protected path " + strings.Join(ib.Protected, intakeJoin)
		return
	}
	generated := r.cfg.GeneratedPaths()
	var outside []string
	for _, p := range ch.paths {
		if !scope.Allowed(p, allowed, r.cfg.Shared, generated) {
			outside = append(outside, p)
		}
	}
	if len(outside) > 0 {
		ib.Skipped = fmt.Sprintf("changes outside the configured scope %s: %s", strings.Join(allowed, intakeJoin), strings.Join(outside, intakeJoin))
		return
	}
	id := intakeID(ib.Name)
	if _, err := Adopt(ctx, r.d, r.dir, AdoptInput{ID: id, Ref: ch.sha, Owner: r.in.Owner, Scope: allowed}); err != nil {
		ib.Skipped = err.Error()
		return
	}
	ib.TaskID = id
	r.used[rule]++
	r.adopted[ch.sha] = true
	err := r.d.journal(EventIntakeAdopted, id, map[string]string{FieldRemote: ib.Remote, FieldBranch: ib.Name, FieldSHA: ch.sha})
	if err != nil {
		ib.Skipped = "adopted as " + id + " but " + err.Error()
	}
}

func shortSHA(sha string) string {
	if len(sha) > shortSHALen {
		return sha[:shortSHALen]
	}
	return sha
}

// intakeID derives a task id from a branch name; an id that stays invalid makes Adopt refuse the branch.
func intakeID(branch string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(branch) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.TrimLeft(b.String(), "._-")
}

// adoptedCommits returns the commits that an adopted or intake-adopted entry names.
func adoptedCommits(entries []registry.Entry) map[string]bool {
	out := map[string]bool{}
	for _, e := range entries {
		if e.Event == EventAdopted || e.Event == EventIntakeAdopted {
			out[e.Fields[FieldSHA]] = true
		}
	}
	return out
}

// overlapping returns the paths that lie under or over a protected path.
func overlapping(paths, protected []string) []string {
	var out []string
	for _, p := range paths {
		if slices.ContainsFunc(protected, func(q string) bool { return scope.Overlap(strings.ToLower(p), strings.ToLower(q)) }) {
			out = append(out, p)
		}
	}
	return out
}

// heldPaths names each changed path that a live task claims, with the task.
func heldPaths(paths []string, tasks []registry.Task, cfg *config.Config) []string {
	generated := cfg.GeneratedPaths()
	var out []string
	for _, p := range paths {
		if scope.Allowed(p, cfg.Shared, generated) {
			continue
		}
		for _, c := range registry.Claims(tasks, "") {
			if scope.Allowed(p, c.Prefixes) {
				out = append(out, p+" (task "+c.Owner+")")
			}
		}
	}
	return out
}

// remoteBranches lists the branch heads of a remote with git ls-remote, sorted by name.
func (d Deps) remoteBranches(ctx context.Context, dir, remote string) ([]remoteBranch, error) {
	out, err := d.Git.Run(ctx, dir, "ls-remote", "--heads", "--", remote)
	if err != nil {
		return nil, fmt.Errorf("list branches of %s: %w", remote, err)
	}
	var branches []remoteBranch
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) != lsRemoteFields || !strings.HasPrefix(f[1], headsRefPrefix) {
			continue
		}
		branches = append(branches, remoteBranch{name: strings.TrimPrefix(f[1], headsRefPrefix), sha: f[0]})
	}
	slices.SortFunc(branches, func(a, b remoteBranch) int { return cmp.Compare(a.name, b.name) })
	return branches, nil
}
