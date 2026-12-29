package queue

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/green"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// Journal events of automatic verify-ahead. A started run ends with ahead-finished, or with
// ahead-skipped when a record of its key already existed.
const (
	EventAheadStarted  = "ahead-started"
	EventAheadFinished = "ahead-finished"
	EventAheadSkipped  = "ahead-skipped"
)

// Results of an ahead run, in the result field of ahead-finished.
const (
	AheadGreen     = "green"
	AheadRed       = "red"
	AheadCancelled = "cancelled"
)

// Reasons for an ahead-skipped entry, in the reason field.
const (
	SkipLoad      = "load"       // the load average is at the limit, or unknown
	SkipBusy      = "busy"       // an ahead run is still live
	SkipNoNext    = "no-next"    // no queued task follows, or it builds on another base
	SkipHasRecord = "has-record" // a green record of the predicted key exists
	SkipNoGates   = "no-gates"   // no gate runs, so a record saves nothing
	SkipReuseOff  = "reuse-off"  // reuse_green is off, so no landing reads the record
)

// Journal field keys of the ahead events.
const (
	// FieldBehind names the task whose landing the ahead run waits behind.
	FieldBehind = "behind"
	// FieldResult is one of the Ahead result constants.
	FieldResult    = "result"
	FieldDurationS = "duration_s"
	reasonConflict = "conflicts with the landing in progress"
	reasonInfra    = "could not run: "
	loadDetail     = "load average %.2f is at or above the limit %.2f"
	loadUnknown    = "load average is unknown: "
)

// AheadEvent describes one step of the automatic verify-ahead run, for the caller to show.
type AheadEvent struct {
	Event    string // EventAheadStarted, EventAheadFinished or EventAheadSkipped
	Task     string // the task verified ahead; the landing task for a skip without a next task
	Behind   string // the task whose landing is in progress
	BaseTip  string // the head that the landing is predicted to make
	Result   string // AheadGreen, AheadRed or AheadCancelled, for a finished event
	Reason   string // why a run was skipped, or why it ended red
	Duration time.Duration
}

// aheadState holds the one background verify-ahead run of a land process. Only the land goroutine
// touches run; the run goroutine touches the fields of its own aheadRun and journals through reg.
type aheadState struct {
	run *aheadRun
	reg registry.Registry
	on  func(AheadEvent)
}

// aheadRun is one live ahead run. err is final once done is closed.
type aheadRun struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
	task   string
	behind string
	head   string
}

// startAhead starts the ahead run for the task that lands after t, while t runs its gates. The run
// is in a tree of its own with COLLAB_PHASE=verify, never land, so gate wrappers give it no priority
// slot. It only writes green records. Whether landing reuses them is reuse_green; with shadow, the
// would_reuse and would_reuse_why fields of the landed entry measure what the run was worth.
// Lean: Collab.Green.ahead_reusable_only_if_landed.
func (l *lander) startAhead(ctx context.Context, t registry.Task, cfg *config.Config, head string) {
	s := l.ahead
	if cfg.VerifyAhead != config.AheadAuto || s == nil {
		return
	}
	skip := func(task, reason, detail string) {
		l.aheadWarn(s.skipped(AheadEvent{Task: task, Behind: t.ID, BaseTip: head, Reason: reason}, detail))
	}
	next, ok := l.nextAfter(t)
	switch {
	case s.run != nil:
		skip(s.run.task, SkipBusy, "")
	case len(cfg.Gates) == 0 && len(cfg.GatePaths) == 0 && len(next.Gates) == 0:
		skip(t.ID, SkipNoGates, "")
	case cfg.ReuseGreen == config.ReuseOff:
		skip(t.ID, SkipReuseOff, "")
	case !ok || next.Base != t.Base:
		skip(t.ID, SkipNoNext, "")
	default:
		limit := cfg.AheadMaxLoad
		if limit == 0 {
			limit = float64(runtime.NumCPU())
		}
		if detail := l.loadBlock(limit); detail != "" {
			skip(next.ID, SkipLoad, detail)
			return
		}
		l.aheadWarn(s.launch(ctx, l.aheadOptions(next), t.ID, head))
	}
}

func (l *lander) aheadOptions(next registry.Task) VerifyOptions {
	return VerifyOptions{
		Git: l.o.Git, Sh: l.o.Sh, Reg: l.o.Reg, Checks: l.o.Checks, Task: next, CommonDir: l.commonDir,
		Phase: green.PhaseVerify, SkipRecorded: true,
	}
}

// loadBlock returns why the host is too busy for an ahead run, or "" when it is not. An unknown
// load blocks: the run is an optimisation and must never add load that it cannot measure.
func (l *lander) loadBlock(limit float64) string {
	if l.o.Load == nil {
		return loadUnknown + "no reader"
	}
	load, err := l.o.Load()
	if err != nil {
		return loadUnknown + err.Error()
	}
	if load >= limit {
		return fmt.Sprintf(loadDetail, load, limit)
	}
	return ""
}

// nextAfter returns the task that the run lands right after t: the next one in the order that
// the caller named, else the first queued submission that this run has not tried yet.
func (l *lander) nextAfter(t registry.Task) (registry.Task, bool) {
	tasks, err := l.o.Reg.List()
	if err != nil {
		l.aheadWarn(fmt.Errorf("list tasks: %w", err))
		return registry.Task{}, false
	}
	if len(l.o.IDs) == 0 {
		for _, c := range unseenQueued(tasks, l.seen) {
			if c.ID != t.ID {
				return c, true
			}
		}
		return registry.Task{}, false
	}
	byID := make(map[string]registry.Task, len(tasks))
	for _, c := range tasks {
		byID[c.ID] = c
	}
	after := false
	for _, id := range l.o.IDs {
		c, listed := byID[id]
		switch {
		case id == t.ID:
			after = true
		case after && listed && c.State == registry.StateQueued:
			return c, true
		}
	}
	return registry.Task{}, false
}

// settleAhead runs before the gates of t. A run for t on the predicted base tip is waited for, so
// the gates can reuse its record, for at most gate_timeout when that is set. Any other run
// predicted a tip that this landing does not build on, so it is cancelled.
func (l *lander) settleAhead(ctx context.Context, t registry.Task, cfg *config.Config, baseTip string) {
	s := l.ahead
	if s == nil || s.run == nil {
		return
	}
	if s.run.task != t.ID || s.run.head != baseTip {
		l.aheadWarn(s.cancel())
		return
	}
	l.aheadWarn(s.await(ctx, cfg.GateTimeout))
}

// cancelAhead ends the live ahead run. The base will not reach its predicted tip, or the run is over.
func (l *lander) cancelAhead() {
	if l.ahead != nil {
		l.aheadWarn(l.ahead.cancel())
	}
}

func (l *lander) aheadWarn(err error) {
	if err != nil && l.o.OnWarn != nil {
		l.o.OnWarn("verify-ahead: " + err.Error())
	}
}

// launch starts the run goroutine and journals ahead-started.
func (s *aheadState) launch(ctx context.Context, o VerifyOptions, behind, head string) error {
	actx, cancel := context.WithCancel(ctx)
	run := &aheadRun{cancel: cancel, done: make(chan struct{}), task: o.Task.ID, behind: behind, head: head}
	s.run = run
	started := s.emit(AheadEvent{Event: EventAheadStarted, Task: run.task, Behind: behind, BaseTip: head})
	go func() {
		defer close(run.done)
		defer cancel()
		began := time.Now()
		res, err := verifyAheadOn(actx, o, head)
		run.err = s.finish(actx, run, res, err, time.Since(began))
	}()
	return started
}

// finish journals how the run ended and returns the error that the land goroutine must report.
func (s *aheadState) finish(actx context.Context, run *aheadRun, res AheadResult, err error, took time.Duration) error {
	e := AheadEvent{Event: EventAheadFinished, Task: run.task, Behind: run.behind, BaseTip: run.head, Duration: took}
	var runErr error
	switch {
	case err == nil && res.Recorded:
		return s.skipped(AheadEvent{Task: run.task, Behind: run.behind, BaseTip: run.head, Reason: SkipHasRecord}, "")
	case err == nil && res.Green:
		e.Result = AheadGreen
	case err == nil && res.Conflict:
		e.Result, e.Reason = AheadRed, reasonConflict
	case err == nil:
		e.Result, e.Reason = AheadRed, oneLine(res.Detail)
	case actx.Err() != nil:
		e.Result = AheadCancelled
	default:
		e.Result, e.Reason = AheadRed, oneLine(reasonInfra+err.Error())
		runErr = err
	}
	return errors.Join(runErr, s.emit(e))
}

func (s *aheadState) skipped(e AheadEvent, detail string) error {
	e.Event = EventAheadSkipped
	if detail != "" {
		return s.emitDetail(e, detail)
	}
	return s.emit(e)
}

func (s *aheadState) emit(e AheadEvent) error { return s.emitDetail(e, "") }

// emitDetail journals e and passes it to the caller. detail goes to the journal and to the caller as the reason text.
func (s *aheadState) emitDetail(e AheadEvent, detail string) error {
	fields := map[string]string{FieldBehind: e.Behind, FieldBaseTip: e.BaseTip}
	if e.Result != "" {
		fields[FieldResult] = e.Result
	}
	if e.Duration > 0 {
		fields[FieldDurationS] = formatSeconds(e.Duration)
	}
	if detail != "" {
		fields[FieldDetail] = detail
		e.Reason += ": " + detail
	}
	if e.Reason != "" {
		fields[FieldReason] = e.Reason
	}
	if s.on != nil {
		s.on(e)
	}
	if err := s.reg.Journal(registry.Entry{Event: e.Event, Task: e.Task, Fields: fields}); err != nil {
		return fmt.Errorf("journal %s: %w", e.Event, err)
	}
	return nil
}

// cancel stops the live run, if any, and waits until its tree is gone.
func (s *aheadState) cancel() error {
	run := s.run
	if run == nil {
		return nil
	}
	s.run = nil
	run.cancel()
	<-run.done
	return run.err
}

// await waits for the live run to end. When limit is set and passes, or ctx ends, it cancels the run.
func (s *aheadState) await(ctx context.Context, limit time.Duration) error {
	run := s.run
	var expired <-chan time.Time
	if limit > 0 {
		timer := time.NewTimer(limit)
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case <-run.done:
		s.run = nil
		return run.err
	case <-expired:
	case <-ctx.Done():
	}
	return s.cancel()
}
