// Package queue lands queued tasks on the base branch, one at a time.
package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/loadavg"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Journal event names.
const (
	EventLanded   = "landed"
	EventConflict = "conflict"
	EventRejected = "rejected"
	EventBounced  = "bounced"
	EventWaived   = "waived"
	// EventLandingStarted is written when a task's landing begins, before any rebase or gate.
	EventLandingStarted = "landing-started"
	// EventLandFailed is written with FieldDetail when a land run stops with an error.
	EventLandFailed = "land-failed"
	// EventLandingIntent is written before the fast-forward, with FieldSubmitted, FieldHead and FieldBaseBefore.
	EventLandingIntent = "landing-intent"
	// EventProtectedHeld is written when a queued task touches protected paths without approval; FieldPaths lists them.
	EventProtectedHeld = "protected-held"
	// EventProtectedLanded is written when a task with approval lands a change to protected paths.
	EventProtectedLanded = "protected-landed"
	// EventRecoveryWarning is written with FieldDetail when landing recovery cannot trust the journal.
	EventRecoveryWarning = "recovery-warning"
	// EventBaseBlocked is written when untracked or ignored files in the base checkout keep a queued task from landing; FieldPaths lists them.
	EventBaseBlocked = "base-blocked"
)

// Reason classes of a rejected landing, in the reason_class field.
const (
	ClassTimeout = "timeout" // a gate or regenerate command ran past gate_timeout
	ClassTest    = "test"    // a gate or regenerate command exited non-zero
	ClassCheck   = "check"   // scope, revert guard, conflict markers, ratchet, or a precondition of the task
	ClassInfra   = "infra"   // a check could not run
)

// Causes of a bounce, in the cause field.
const (
	CauseCommit  = "commit"  // the new tip descends from the submitted commit
	CauseRewrite = "rewrite" // the new tip does not descend from it
	CauseDirty   = "dirty"   // the worktree has uncommitted changes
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
	FieldOverrode   = "overrode"
	FieldKept       = "kept"
	FieldSubmitted  = "sha"
	// FieldTip is the new tip of a branch that moved after submit.
	FieldTip = "tip"
	// FieldArtifacts names the directory that holds the artifacts of a rejected task.
	FieldArtifacts = "artifacts"
	// FieldRecovered is "true" on a landed entry that finished an interrupted landing.
	FieldRecovered = "recovered"
	// FieldGates is "reused" on a landed entry whose gates a green record replaced.
	FieldGates = "gates"
	// FieldWouldReuse is "true" or "false" in shadow mode: whether a record matched.
	FieldWouldReuse = "would_reuse"
	// FieldWouldReuseWhy is why no record matched: green.MissNoRecord, MissBaseMoved or MissGatesChanged.
	FieldWouldReuseWhy = "would_reuse_why"
	// FieldGreenWrite carries the error of a green record that could not be written; the landing went on.
	FieldGreenWrite = "green_write_failed"
	greenWriteNote  = "green record not written: "
	// FieldBaseTip and FieldPhase describe a verified entry.
	FieldBaseTip = "base_tip"
	FieldPhase   = "phase"
	// Durations in seconds.
	FieldLockWaitS = "lock_wait_s"
	FieldRebaseS   = "rebase_s"
	FieldGateS     = "gate_s"
	FieldMergeS    = "merge_s"
	// FieldReasonClass is one of the Class constants.
	FieldReasonClass = "reason_class"
	// FieldOldTip, FieldNewTip and FieldCause describe a bounce.
	FieldOldTip = "old_tip"
	FieldNewTip = "new_tip"
	FieldCause  = "cause"
	// FieldBaseMismatch is <stored>..<computed> when the task base differs from the merge base of its branch.
	FieldBaseMismatch = "base_mismatch"
	// FieldPaths lists protected paths, separated by pathSep.
	FieldPaths = "paths"
)

const (
	// MaxDetailBytes caps the text a rejection stores in a task Detail or journal field.
	MaxDetailBytes = 4096
	// DetailChangedAfterSubmit ends the Detail of a task whose branch moved after it was queued.
	DetailChangedAfterSubmit = "after submit; run collab sync, re-run the gate, then collab submit"

	headRef = "HEAD"

	valueTrue     = "true"
	gatesReused   = "reused"
	noteRecovered = "interrupted landing recovered"

	detailNoBase = "task record has no base; start the task again"
	skipPrefix   = "skipped: "

	pathSep        = ", "
	heldFormat     = "held: touches protected paths %s; approve with collab scope add %s --allow-protected"
	secondsPrec    = 1
	unreadableNote = "journal has %d unreadable lines, so task %s may have an interrupted landing that recovery cannot see"
)

// Options configures Land.
type Options struct {
	Git gitx.Runner
	Sh  cmdx.Runner
	Reg registry.Registry
	// OnOutcome is called as each outcome settles, before Land returns.
	OnOutcome func(Outcome)
	// OnGate is called as each gate starts.
	OnGate func(GateStart)
	// OnReuse is called when a green record replaces a task's gates.
	OnReuse func(GateReuse)
	// OnWarn is called with a problem that did not stop the run, such as a journal that recovery cannot trust.
	OnWarn func(string)
	// OnAhead is called for each step of the automatic verify-ahead run, from the land or the run goroutine.
	OnAhead func(AheadEvent)
	// Load reads the 1-minute load average; verify_ahead does not start a run when it errors.
	Load   func() (float64, error)
	IDs    []string      // when set, land only these queued tasks, in this order
	Checks []check.Check // run in order after the rebase, before the gates
	Wait   bool          // wait for the land lock instead of failing with registry.ErrBusy
}

// GateStart describes a gate that is about to run.
type GateStart struct {
	Task    string
	Command string
	Log     string // file that receives the gate output
	N       int    // 1-based position among the task's gates
	Total   int
}

// GateReuse describes a landing that skipped its gates because a green record matched.
type GateReuse struct {
	Task   string
	Record string // tree of the record, the first part of its key
}

// Outcome is the result for one queued task.
type Outcome struct {
	Task   string
	State  registry.State // landed, conflict, rejected, active (bounced) or queued (held); stored state if skipped, "" if gone
	Detail string
	Head   string // new base tip when landed
	// Class is the reason class of a rejection or the cause of a bounce; Reason is its one-line summary.
	Class  string
	Reason string
	// Timing lists the seconds each phase took, for example "rebase 0.4s, gates 12.0s".
	Timing string
	// Held lists the paths that keep a queued task from landing: protected paths without
	// approval, or untracked files in the base checkout.
	Held []string
	// Protected lists the protected paths that a landing changed with approval.
	Protected []string
	// Waived lists the findings that the task declared and the landing let through.
	Waived []check.Finding
}

// verdict is how a task ends: a state, a journal event and its fields.
type verdict struct {
	fields map[string]string
	state  registry.State
	event  string
	detail string
	head   string
}

// lander holds the per-run state of one Land call. base is set per task.
type lander struct {
	mark *marker
	// ahead is the automatic verify-ahead state, shared by every task of the run.
	ahead *aheadState
	// seen is the set of submissions that the run has tried, shared by every task of the run.
	seen map[string]bool
	// holds releases the tree locks of this run, by tree path.
	holds map[string]func() error
	// took holds the seconds fields of one task; nil outside a landing.
	took map[string]time.Duration
	// mergeStart is when the fast-forward began; zero outside a fresh landing.
	mergeStart time.Time
	commonDir  string
	base       string
	running    string // id of the task being landed, for the land-failed entry
	// wouldReuse is "true" or "false" once shadow mode compared the record store; "" otherwise.
	wouldReuse string
	// reuseWhy is the miss reason of the record store lookup, "" on a hit or when reuse_green is off.
	reuseWhy string
	// baseMismatch is <stored>..<computed> when the guard base differs from the stored task base.
	baseMismatch string
	// greenWrite is the error text of a green record write that failed after the gates passed.
	greenWrite string
	// waived lists the findings that the checks waived.
	waived []check.Finding
	// protected lists approved protected paths that the landing changes.
	protected []string
	o         Options
	// lockWait is how long this run waited for the land lock; the first task reports it.
	lockWait time.Duration
	// retention is log_retention of the newest config this run read.
	retention int
	// reused is set when a green record replaced the gates of this task.
	reused bool
	// pruned is set once the run has pruned the green records.
	pruned bool
}

// Land processes every queued task in queue order, including tasks submitted during the run,
// and returns one Outcome per task.
// An error means the run stopped early; outcomes so far are still returned.
func Land(ctx context.Context, dir string, o Options) (outcomes []Outcome, err error) {
	repo, err := gitx.Discover(ctx, o.Git, dir)
	if err != nil {
		return nil, fmt.Errorf("discover repository: %w", err)
	}
	lockStart := time.Now()
	unlock, err := o.Reg.LandLock(ctx, o.Wait)
	if err != nil {
		return nil, fmt.Errorf("take land lock: %w", err)
	}
	lockWait := time.Since(lockStart)
	defer func() {
		if uerr := unlock(); uerr != nil {
			err = errors.Join(err, fmt.Errorf("release land lock: %w", uerr))
		}
	}()

	tasks, err := o.Reg.List()
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	chosen, err := chooseByID(tasks, o.IDs)
	if err != nil {
		return nil, err
	}
	if o.Load == nil {
		o.Load = loadavg.One
	}
	l := &lander{o: o, commonDir: repo.CommonDir, lockWait: lockWait}
	l.mark = l.newMarker()
	l.ahead = &aheadState{reg: o.Reg, on: o.OnAhead}
	defer func() {
		if err != nil {
			err = errors.Join(err, l.journalLandFailed(l.running, err))
		}
		err = errors.Join(err, l.mark.clear(), l.pruneState())
	}()
	outcomes, err = l.finishLanded(ctx, tasks)
	for _, out := range outcomes {
		l.report(out)
	}
	if err != nil {
		return outcomes, err
	}
	// A task can be submitted, moved or unsubmitted while the run works, so the run lands the head
	// of the queue and lists again after each task. Named ids keep the order that the caller gave.
	seen := map[string]bool{}
	l.seen = seen
	// Registered after the marker defer, so it runs first: the run ends before the marker clears.
	defer l.cancelAhead()
	for {
		batch := unseenQueued(tasks, seen)
		if chosen != nil {
			batch = chosen
		} else if len(batch) > 1 {
			batch = batch[:1]
		}
		if len(batch) == 0 {
			return outcomes, nil
		}
		for _, t := range batch {
			if err := ctx.Err(); err != nil {
				return outcomes, fmt.Errorf("land %s: %w", t.ID, err)
			}
			seen[submissionKey(t)] = true
			l.running = t.ID
			out, err := l.landOne(ctx, t)
			if cerr := l.mark.clear(); cerr != nil {
				err = errors.Join(err, cerr)
			}
			if err != nil || out.State != registry.StateLanded {
				// The base will not reach the predicted tip, so the run is useless.
				l.cancelAhead()
			}
			if err != nil {
				return outcomes, fmt.Errorf("land %s: %w", t.ID, err)
			}
			if out.State == registry.StateQueued {
				// Submitted again under this run's own attempt: the next run takes the new submission.
				seen[t.ID] = true
			}
			outcomes = append(outcomes, out)
			l.report(out)
		}
		if chosen != nil {
			return outcomes, nil
		}
		if tasks, err = o.Reg.List(); err != nil {
			return outcomes, fmt.Errorf("list tasks: %w", err)
		}
	}
}

// chooseByID returns the queued tasks named by ids, in that order. It returns nil when ids is
// empty, and an error when an id is unknown, repeated or not queued, before anything lands.
func chooseByID(tasks []registry.Task, ids []string) ([]registry.Task, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	byID := make(map[string]registry.Task, len(tasks))
	for _, t := range tasks {
		byID[t.ID] = t
	}
	chosen := make([]registry.Task, 0, len(ids))
	listed := map[string]bool{}
	for _, id := range ids {
		t, ok := byID[id]
		switch {
		case listed[id]:
			return nil, fmt.Errorf("land takes queued task ids: %q is listed twice", id)
		case !ok:
			return nil, fmt.Errorf("land takes queued task ids: %q is unknown", id)
		case t.State != registry.StateQueued:
			return nil, fmt.Errorf("land takes queued task ids: %q is not queued (%s)", id, t.State)
		}
		listed[id] = true
		chosen = append(chosen, t)
	}
	return chosen, nil
}

// unseenQueued returns the queued submissions that this run has not tried yet, in queue order.
// A task that stays queued after its attempt would otherwise loop forever.
func unseenQueued(tasks []registry.Task, seen map[string]bool) []registry.Task {
	var out []registry.Task
	for _, t := range registry.Queued(tasks) {
		if !seen[submissionKey(t)] && !seen[t.ID] {
			out = append(out, t)
		}
	}
	return out
}

func submissionKey(t registry.Task) string { return t.ID + "@" + t.SubmittedSHA }

func (l *lander) report(out Outcome) {
	if l.o.OnOutcome != nil {
		l.o.OnOutcome(out)
	}
}

func (l *lander) journalLandingStarted(t registry.Task) error {
	entry := registry.Entry{Event: EventLandingStarted, Task: t.ID, Fields: map[string]string{FieldSubmitted: t.SubmittedSHA}}
	if err := l.o.Reg.Journal(entry); err != nil {
		return fmt.Errorf("journal %s: %w", EventLandingStarted, err)
	}
	return nil
}

// journalLandFailed records why a run stopped, task being the one in progress.
func (l *lander) journalLandFailed(task string, cause error) error {
	entry := registry.Entry{Event: EventLandFailed, Task: task, Fields: map[string]string{
		FieldDetail: capHead(cause.Error(), MaxDetailBytes),
	}}
	if err := l.o.Reg.Journal(entry); err != nil {
		return fmt.Errorf("journal %s: %w", EventLandFailed, err)
	}
	return nil
}

func (l *lander) baseRef() string { return "refs/heads/" + l.base }

func (l *lander) git(ctx context.Context, dir string, args ...string) (string, error) {
	return l.o.Git.Run(ctx, dir, args...)
}

// gitLit runs git with pathspec magic off, for paths that came out of git itself.
func (l *lander) gitLit(ctx context.Context, dir string, args ...string) (string, error) {
	return l.o.Git.Run(ctx, dir, append([]string{"--literal-pathspecs"}, args...)...)
}

// landOne takes a task from the queue to its final state.
func (l *lander) landOne(ctx context.Context, t registry.Task) (Outcome, error) {
	if cur, ok, err := l.stillQueued(ctx, t); err != nil {
		return Outcome{}, err
	} else if !ok {
		return skipped(t, cur), nil
	}
	if err := l.journalLandingStarted(t); err != nil {
		return Outcome{}, err
	}
	l.mark.begin(t.ID)
	if err := l.mark.phase(PhaseRebase); err != nil {
		return Outcome{}, err
	}
	tl := &lander{o: l.o, commonDir: l.commonDir, base: t.Base, mark: l.mark, ahead: l.ahead, seen: l.seen, took: map[string]time.Duration{FieldLockWaitS: l.lockWait}}
	l.lockWait = 0
	v, baseTip, err := tl.prepareBase(ctx, t)
	if err != nil {
		return Outcome{}, err
	}
	var cfg *config.Config
	if v == nil {
		cfg, v, err = tl.loadConfig(ctx, baseTip)
		if err != nil {
			return Outcome{}, err
		}
		if cfg != nil {
			l.retention = cfg.LogRetention
		}
	}
	if v == nil {
		if out, ok, err := tl.recoverLanding(ctx, t, baseTip, cfg.Keep); err != nil || ok {
			return out, err
		}
	}
	if v == nil {
		v, err = tl.bounce(ctx, t, baseTip)
		if err != nil {
			return Outcome{}, err
		}
	}
	var head string
	if v == nil {
		// A dirty base fails the fast-forward, so refuse before a gate spends minutes.
		if err = tl.requireCleanBase(ctx); err != nil {
			return Outcome{}, err
		}
		v, head, err = tl.attempt(ctx, t, cfg, baseTip)
		if err != nil {
			return Outcome{}, err
		}
	}
	if v != nil {
		return tl.settle(ctx, t, *v)
	}
	return tl.land(ctx, t, baseTip, head, cfg.Keep)
}

// prepareBase checks the task's base name and resolves its tip. A verdict rejects the task.
func (l *lander) prepareBase(ctx context.Context, t registry.Task) (*verdict, string, error) {
	switch {
	case t.Base == "":
		return rejectedBy(detailNoBase), "", nil
	case strings.HasPrefix(t.Base, "-"):
		return rejectedBy(fmt.Sprintf("task record has an invalid base %q; start the task again", t.Base)), "", nil
	}
	tip, err := l.git(ctx, l.commonDir, "rev-parse", "--verify", l.baseRef())
	if gitx.ExitCode(err) > 0 {
		return rejectedBy(fmt.Sprintf("base branch %s does not exist", t.Base)), "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("resolve base %s: %w", t.Base, err)
	}
	return nil, tip, nil
}

// loadConfig reads the config at the base tip; a base without one rejects the task.
func (l *lander) loadConfig(ctx context.Context, baseTip string) (*config.Config, *verdict, error) {
	cfg, err := config.LoadRef(ctx, l.o.Git, l.commonDir, baseTip)
	if errors.Is(err, config.ErrNotEnabled) {
		return nil, rejectedBy(err.Error()), nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load config at %s: %w", baseTip, err)
	}
	return cfg, nil, nil
}

func rejectedBy(reason string) *verdict {
	return &verdict{
		state: registry.StateRejected, event: EventRejected, detail: reason,
		fields: map[string]string{FieldReason: oneLine(reason), FieldReasonClass: ClassCheck},
	}
}

// attempt rebases and verifies the task in a throwaway worktree. It returns the rebased head
// when the task is ready to land, or a verdict that ends it.
func (l *lander) attempt(ctx context.Context, t registry.Task, cfg *config.Config, baseTip string) (v *verdict, head string, err error) {
	if err := l.clearRejected(t.ID); err != nil {
		return nil, "", err
	}
	wt, err := l.addLandTree(ctx, t)
	if wt != "" {
		defer func() {
			if rerr := l.removeLandTree(context.WithoutCancel(ctx), wt); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}()
	}
	if err != nil {
		return nil, "", err
	}
	v, head, err = l.prepare(ctx, wt, t, cfg, baseTip)
	if err == nil && v != nil && v.event == EventRejected {
		l.attachArtifacts(wt, t, cfg.Artifacts, v)
	}
	return v, head, err
}

// prepare rebases onto baseTip and runs regeneration, checks and gates in the land worktree.
func (l *lander) prepare(ctx context.Context, wt string, t registry.Task, cfg *config.Config, baseTip string) (*verdict, string, error) {
	guardBase, err := l.guardBase(ctx, wt, t.BaseSHA, baseTip)
	if err != nil {
		return nil, "", err
	}
	rebaseStart := time.Now()
	v, err := l.rebase(ctx, wt, cfg, baseTip)
	l.took[FieldRebaseS] = time.Since(rebaseStart)
	if err != nil || v != nil {
		return v, "", err
	}
	if v, err := l.checkMerges(ctx, wt, cfg, baseTip, t.SubmittedSHA); err != nil || v != nil {
		return v, "", err
	}
	if err := l.mark.phase(PhaseChecks); err != nil {
		return nil, "", err
	}
	head, v, err := l.regenerate(ctx, wt, cfg)
	if err != nil || v != nil {
		return v, "", err
	}
	if err := l.mark.setHead(head); err != nil {
		return nil, "", err
	}
	if v, err := l.holdBlocked(ctx, t, baseTip, head); err != nil || v != nil {
		return v, "", err
	}
	if v, err := l.holdProtected(ctx, wt, t, cfg, baseTip, head); err != nil || v != nil {
		return v, "", err
	}
	tasks, err := l.o.Reg.List()
	if err != nil {
		return nil, "", fmt.Errorf("list tasks: %w", err)
	}
	in := check.Input{
		Config: cfg, Dir: wt, CommonDir: l.commonDir, BaseSHA: guardBase,
		BaseTip: baseTip, Head: head, Task: t, Others: registry.Claims(tasks, t.ID),
	}
	if v, err := l.runChecks(ctx, in); err != nil || v != nil {
		return v, "", err
	}
	if err := l.mark.phase(PhaseGates); err != nil {
		return nil, "", err
	}
	l.settleAhead(ctx, t, cfg, baseTip)
	l.startAhead(ctx, t, cfg, head)
	v, err = l.gatesOrReuse(ctx, wt, cfg, t, baseTip, head)
	return v, head, err
}

// land moves the base to head and records the landing. From the fast-forward on, a cancelled
// context must not leave half the work undone.
func (l *lander) land(ctx context.Context, t registry.Task, baseTip, head string, keep []string) (Outcome, error) {
	if cur, ok, err := l.stillQueued(ctx, t); err != nil {
		return Outcome{}, err
	} else if !ok {
		return skipped(t, cur), nil
	}
	if err := ctx.Err(); err != nil {
		return Outcome{}, err
	}
	ctx = context.WithoutCancel(ctx)
	if err := l.mark.phase(PhaseFastForward); err != nil {
		return Outcome{}, err
	}
	intent := registry.Entry{Event: EventLandingIntent, Task: t.ID, Fields: map[string]string{
		FieldSubmitted: t.SubmittedSHA, FieldHead: head, FieldBaseBefore: baseTip,
	}}
	if err := l.o.Reg.Journal(intent); err != nil {
		return Outcome{}, fmt.Errorf("journal %s: %w", EventLandingIntent, err)
	}
	l.mergeStart = time.Now()
	if err := l.fastForward(ctx, baseTip, head); err != nil {
		return Outcome{}, err
	}
	return l.finishLanding(ctx, t, baseTip, head, keep, false)
}

// finishLanding records a landing whose commits are on the base: it marks the task landed,
// cleans up and journals the result.
func (l *lander) finishLanding(ctx context.Context, t registry.Task, baseBefore, head string, keep []string, recovered bool) (Outcome, error) {
	overrode, err := l.markLanded(ctx, t)
	if err != nil {
		return Outcome{}, err
	}
	return l.completeLanding(ctx, t, baseBefore, head, keep, recovered, overrode)
}

// completeLanding cleans up after a landing and writes the landed entry that closes its intent.
func (l *lander) completeLanding(ctx context.Context, t registry.Task, baseBefore, head string, keep []string, recovered bool, overrode string) (Outcome, error) {
	res := l.cleanup(ctx, t, head, keep)
	if recovered {
		res.note = joinNotes(noteRecovered, res.note)
	}
	if res.note != "" {
		if err := l.setDetail(ctx, t.ID, res.note); err != nil {
			return Outcome{}, err
		}
	}
	fields := map[string]string{FieldBaseBefore: baseBefore, FieldBaseAfter: head, FieldHead: head}
	if overrode != "" {
		fields[FieldOverrode] = overrode
	}
	if res.kept != "" {
		fields[FieldKept] = res.kept
	}
	if recovered {
		fields[FieldRecovered] = valueTrue
	}
	if l.reused {
		fields[FieldGates] = gatesReused
	}
	if l.wouldReuse != "" {
		fields[FieldWouldReuse] = l.wouldReuse
	}
	if l.reuseWhy != "" {
		fields[FieldWouldReuseWhy] = l.reuseWhy
	}
	if l.greenWrite != "" {
		fields[FieldGreenWrite] = l.greenWrite
	}
	if l.baseMismatch != "" {
		fields[FieldBaseMismatch] = l.baseMismatch
	}
	if !l.mergeStart.IsZero() {
		l.took[FieldMergeS] = time.Since(l.mergeStart)
	}
	l.stamp(fields, FieldLockWaitS, FieldRebaseS, FieldGateS, FieldMergeS)
	if err := l.o.Reg.Journal(registry.Entry{Event: EventLanded, Task: t.ID, Fields: fields}); err != nil {
		return Outcome{}, fmt.Errorf("journal %s: %w", EventLanded, err)
	}
	if len(l.protected) > 0 {
		entry := registry.Entry{Event: EventProtectedLanded, Task: t.ID, Fields: map[string]string{FieldPaths: strings.Join(l.protected, pathSep)}}
		if err := l.o.Reg.Journal(entry); err != nil {
			return Outcome{}, fmt.Errorf("journal %s: %w", EventProtectedLanded, err)
		}
	}
	var writeNote string
	if l.greenWrite != "" {
		writeNote = greenWriteNote + l.greenWrite
	}
	return Outcome{
		Task: t.ID, State: registry.StateLanded, Detail: joinNotes(res.note, writeNote), Head: head,
		Timing: timingText(l.took), Protected: l.protected, Waived: l.waived,
	}, nil
}

func joinNotes(notes ...string) string {
	var kept []string
	for _, n := range notes {
		if n != "" {
			kept = append(kept, n)
		}
	}
	return strings.Join(kept, noteSep)
}

// settle records a verdict that did not land the task. It writes nothing when the task
// changed since it was listed.
func (l *lander) settle(ctx context.Context, t registry.Task, v verdict) (Outcome, error) {
	cur, ok, err := l.compareAndSet(ctx, t, func(cur *registry.Task) {
		cur.State, cur.Detail = v.state, v.detail
		// A held task keeps its place in the queue.
		if v.state != registry.StateQueued {
			cur.QueuedAt = time.Time{}
		}
	})
	if err != nil {
		return Outcome{}, err
	}
	if !ok {
		return skipped(t, cur), nil
	}
	if v.event == EventRejected {
		l.stamp(v.fields, FieldGateS)
	}
	if l.baseMismatch != "" {
		v.fields[FieldBaseMismatch] = l.baseMismatch
	}
	entry := registry.Entry{Event: v.event, Task: t.ID, Fields: v.fields}
	if err := l.o.Reg.Journal(entry); err != nil {
		return Outcome{}, fmt.Errorf("journal %s: %w", v.event, err)
	}
	out := Outcome{
		Task: t.ID, State: v.state, Detail: v.detail, Head: v.head, Timing: timingText(l.took),
		Class: cmp.Or(v.fields[FieldReasonClass], v.fields[FieldCause]), Reason: v.fields[FieldReason], Waived: l.waived,
	}
	if v.event == EventProtectedHeld || v.event == EventBaseBlocked {
		out.Held = strings.Split(v.fields[FieldPaths], pathSep)
	}
	return out, nil
}

// skipped is the outcome of a task that is no longer the queued submission the run listed.
func skipped(t registry.Task, cur registry.Task) Outcome {
	why := "no longer queued"
	if cur.State == registry.StateQueued {
		why = "submitted again"
	}
	return Outcome{Task: t.ID, State: cur.State, Detail: skipPrefix + why}
}

// withLock runs fn under the registry lock.
func (l *lander) withLock(ctx context.Context, fn func() error) (err error) {
	unlock, err := l.o.Reg.Lock(ctx)
	if err != nil {
		return fmt.Errorf("lock registry: %w", err)
	}
	defer func() {
		if uerr := unlock(); uerr != nil {
			err = errors.Join(err, fmt.Errorf("unlock registry: %w", uerr))
		}
	}()
	return fn()
}

// stillQueued reports whether the stored task is still the queued submission of the snapshot.
func (l *lander) stillQueued(ctx context.Context, t registry.Task) (cur registry.Task, ok bool, err error) {
	err = l.withLock(ctx, func() error {
		var gerr error
		cur, gerr = l.o.Reg.Get(t.ID)
		return gerr
	})
	if errors.Is(err, registry.ErrNotFound) {
		return registry.Task{ID: t.ID}, false, nil
	}
	if err != nil {
		return cur, false, fmt.Errorf("get task %s: %w", t.ID, err)
	}
	return cur, sameSubmission(cur, t), nil
}

func sameSubmission(cur, snap registry.Task) bool {
	return cur.State == registry.StateQueued && cur.SubmittedSHA == snap.SubmittedSHA
}

// compareAndSet applies mutate only while the stored task is still the queued snapshot.
func (l *lander) compareAndSet(ctx context.Context, snap registry.Task, mutate func(*registry.Task)) (cur registry.Task, ok bool, err error) {
	err = l.withLock(ctx, func() error {
		var gerr error
		if cur, gerr = l.o.Reg.Get(snap.ID); gerr != nil {
			return fmt.Errorf("get task %s: %w", snap.ID, gerr)
		}
		if !sameSubmission(cur, snap) {
			return nil
		}
		mutate(&cur)
		ok = true
		if perr := l.o.Reg.Put(cur); perr != nil {
			return fmt.Errorf("put task %s: %w", snap.ID, perr)
		}
		return nil
	})
	return cur, ok, err
}

// markLanded records the landing after the base moved. The work is on the base whatever the
// record says now; it returns the state it overrode, if any.
func (l *lander) markLanded(ctx context.Context, snap registry.Task) (overrode string, err error) {
	err = l.withLock(ctx, func() error {
		cur, gerr := l.o.Reg.Get(snap.ID)
		if gerr != nil {
			return fmt.Errorf("get task %s: %w", snap.ID, gerr)
		}
		if !sameSubmission(cur, snap) {
			overrode = fmt.Sprintf("%s submitted %s", cur.State, cur.SubmittedSHA)
		}
		cur.State, cur.Detail, cur.SubmittedSHA = registry.StateLanded, "", snap.SubmittedSHA
		cur.QueuedAt = time.Time{}
		if perr := l.o.Reg.Put(cur); perr != nil {
			return fmt.Errorf("put task %s: %w", snap.ID, perr)
		}
		return nil
	})
	return overrode, err
}

// setDetail updates the Detail of a landed task.
func (l *lander) setDetail(ctx context.Context, id, detail string) error {
	return l.withLock(ctx, func() error {
		cur, err := l.o.Reg.Get(id)
		if err != nil {
			return fmt.Errorf("get task %s: %w", id, err)
		}
		if cur.State != registry.StateLanded {
			return nil
		}
		cur.Detail = detail
		if err := l.o.Reg.Put(cur); err != nil {
			return fmt.Errorf("put task %s: %w", id, err)
		}
		return nil
	})
}
