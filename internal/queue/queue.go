// Package queue lands queued tasks on the base branch, one at a time.
package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Journal event names.
const (
	EventLanded   = "landed"
	EventConflict = "conflict"
	EventRejected = "rejected"
	EventBounced  = "bounced"
	EventWaived   = "waived"
)

// Journal field keys.
const (
	FieldBaseBefore = "base_before"
	FieldBaseAfter  = "base_after"
	FieldHead       = "head"
	FieldFiles      = "files"
	FieldCheck      = "check"
	FieldGate       = "gate"
	FieldDetail     = "detail"
	FieldReason     = "reason"
	FieldPath       = "path"
	FieldCommit     = "commit"
)

const (
	// MaxDetailBytes caps the text a rejection stores in a task Detail or journal field.
	MaxDetailBytes = 4096
	// DetailChangedAfterSubmit is the Detail of a task that moved after it was queued.
	DetailChangedAfterSubmit = "changed after submit; submit again"

	headRef = "HEAD"
)

// Options configures Land.
type Options struct {
	Git    gitx.Runner
	Sh     cmdx.Runner
	Reg    registry.Registry
	Checks []check.Check // run in order after the rebase, before the gates
	Wait   bool          // wait for the land lock instead of failing with registry.ErrBusy
}

// Outcome is the result for one queued task.
type Outcome struct {
	Task   string
	State  registry.State // landed, conflict, rejected, or active (bounced)
	Detail string
	Head   string // new base tip when landed
}

// verdict is how a task ends: a state, a journal event and its fields.
type verdict struct {
	fields map[string]string
	state  registry.State
	event  string
	detail string
	head   string
}

// lander holds the per-run state of one Land call.
type lander struct {
	commonDir string
	base      string
	o         Options
}

// Land processes every queued task in queue order and returns one Outcome per task.
// An error means the run stopped early; outcomes so far are still returned.
func Land(ctx context.Context, dir string, o Options) (outcomes []Outcome, err error) {
	repo, err := gitx.Discover(ctx, o.Git, dir)
	if err != nil {
		return nil, fmt.Errorf("discover repository: %w", err)
	}
	base, err := baseBranch(ctx, o.Git, repo)
	if err != nil {
		return nil, err
	}
	unlock, err := o.Reg.LandLock(ctx, o.Wait)
	if err != nil {
		return nil, fmt.Errorf("take land lock: %w", err)
	}
	defer func() {
		if uerr := unlock(); uerr != nil {
			err = errors.Join(err, fmt.Errorf("release land lock: %w", uerr))
		}
	}()

	tasks, err := o.Reg.List()
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	l := &lander{o: o, commonDir: repo.CommonDir, base: base}
	for _, t := range registry.Queued(tasks) {
		out, err := l.landOne(ctx, t)
		if err != nil {
			return outcomes, fmt.Errorf("land %s: %w", t.ID, err)
		}
		outcomes = append(outcomes, out)
	}
	return outcomes, nil
}

// baseBranch reads the base branch name from the checkout around dir, or from HEAD of a
// bare repository that has no checkout.
func baseBranch(ctx context.Context, git gitx.Runner, repo gitx.Repo) (string, error) {
	if repo.Top != "" {
		cfg, err := config.LoadFile(repo.Top)
		if err == nil {
			return cfg.Base, nil
		}
		if !errors.Is(err, config.ErrNotEnabled) {
			return "", fmt.Errorf("load config: %w", err)
		}
	}
	cfg, err := config.LoadRef(ctx, git, repo.CommonDir, headRef)
	if err != nil {
		return "", fmt.Errorf("load config: %w", err)
	}
	return cfg.Base, nil
}

func (l *lander) baseRef() string { return "refs/heads/" + l.base }

func (l *lander) git(ctx context.Context, dir string, args ...string) (string, error) {
	return l.o.Git.Run(ctx, dir, args...)
}

// landOne takes a task from the queue to its final state.
func (l *lander) landOne(ctx context.Context, t registry.Task) (Outcome, error) {
	baseTip, err := l.git(ctx, l.commonDir, "rev-parse", "--verify", l.baseRef())
	if err != nil {
		return Outcome{}, fmt.Errorf("resolve base %s: %w", l.base, err)
	}
	cfg, err := config.LoadRef(ctx, l.o.Git, l.commonDir, baseTip)
	if err != nil {
		return Outcome{}, fmt.Errorf("load config at %s: %w", baseTip, err)
	}
	v, err := l.bounce(ctx, t)
	if err != nil {
		return Outcome{}, err
	}
	if v == nil {
		v, err = l.attempt(ctx, t, cfg, baseTip)
		if err != nil {
			return Outcome{}, err
		}
	}
	return l.settle(ctx, t, *v)
}

// attempt rebases and verifies the task, then fast-forwards the base when all passes.
func (l *lander) attempt(ctx context.Context, t registry.Task, cfg *config.Config, baseTip string) (v *verdict, err error) {
	wt, err := l.addLandTree(ctx, t)
	if err != nil {
		return nil, err
	}
	defer func() {
		if rerr := l.removeLandTree(context.WithoutCancel(ctx), wt); rerr != nil {
			err = errors.Join(err, rerr)
		}
	}()
	v, head, err := l.prepare(ctx, wt, t, cfg, baseTip)
	if err != nil || v != nil {
		return v, err
	}
	if err := l.fastForward(ctx, baseTip, head); err != nil {
		return nil, err
	}
	note := l.cleanup(ctx, t, head)
	return &verdict{
		state: registry.StateLanded, event: EventLanded, detail: note, head: head,
		fields: map[string]string{FieldBaseBefore: baseTip, FieldBaseAfter: head, FieldHead: head},
	}, nil
}

// prepare rebases onto baseTip and runs regeneration, checks and gates in the land worktree.
func (l *lander) prepare(ctx context.Context, wt string, t registry.Task, cfg *config.Config, baseTip string) (*verdict, string, error) {
	if v, err := l.rebase(ctx, wt, cfg, baseTip); err != nil || v != nil {
		return v, "", err
	}
	if v, err := l.regenerate(ctx, wt, cfg); err != nil || v != nil {
		return v, "", err
	}
	head, err := l.git(ctx, wt, "rev-parse", headRef)
	if err != nil {
		return nil, "", fmt.Errorf("resolve rebased head: %w", err)
	}
	in := check.Input{
		Config: cfg, Dir: wt, CommonDir: l.commonDir, BaseSHA: t.BaseSHA,
		BaseTip: baseTip, Head: head, Task: t,
	}
	if v, err := l.runChecks(ctx, in); err != nil || v != nil {
		return v, "", err
	}
	v, err := l.runGates(ctx, wt, cfg)
	return v, head, err
}

// settle records the final state and journal line of a task.
func (l *lander) settle(ctx context.Context, t registry.Task, v verdict) (Outcome, error) {
	if err := l.setState(ctx, t.ID, v.state, v.detail); err != nil {
		return Outcome{}, err
	}
	entry := registry.Entry{Event: v.event, Task: t.ID, Fields: v.fields}
	if err := l.o.Reg.Journal(entry); err != nil {
		return Outcome{}, fmt.Errorf("journal %s: %w", v.event, err)
	}
	return Outcome{Task: t.ID, State: v.state, Detail: v.detail, Head: v.head}, nil
}

// setState rewrites the task under the registry lock, so concurrent edits survive.
func (l *lander) setState(ctx context.Context, id string, state registry.State, detail string) (err error) {
	unlock, err := l.o.Reg.Lock(ctx)
	if err != nil {
		return fmt.Errorf("lock registry: %w", err)
	}
	defer func() {
		if uerr := unlock(); uerr != nil {
			err = errors.Join(err, fmt.Errorf("unlock registry: %w", uerr))
		}
	}()
	cur, err := l.o.Reg.Get(id)
	if err != nil {
		return fmt.Errorf("get task %s: %w", id, err)
	}
	cur.State, cur.Detail = state, detail
	cur.QueuedAt = time.Time{}
	if err := l.o.Reg.Put(cur); err != nil {
		return fmt.Errorf("put task %s: %w", id, err)
	}
	return nil
}
