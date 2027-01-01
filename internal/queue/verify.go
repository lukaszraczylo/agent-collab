package queue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/green"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	logsDir       = "logs"
	gateLogSuffix = ".log"
	gateLogHeader = "== gate %d/%d: %s ==\n"
	logMode       = 0o600
	gateReuseNote = "gates reused (green record %s)\n"
	shortTreeLen  = 8

	regenerateSubject = "chore: regenerate "
	findingSep        = "\n"
	checkNameSep      = ", "
)

// regenerate reruns every generated command and commits the paths it changed. It returns the
// head the checks and gates must see; side effects outside the generated paths reject the task.
func (l *lander) regenerate(ctx context.Context, wt string, cfg *config.Config) (string, *verdict, error) {
	head, err := l.git(ctx, wt, "rev-parse", headRef)
	if err != nil {
		return "", nil, fmt.Errorf("resolve rebased head: %w", err)
	}
	for _, g := range cfg.Generated {
		label := "regenerate " + g.Path + ": " + g.Regenerate
		if v, err := l.runRegenerate(ctx, wt, g, cfg.GateTimeout); err != nil || v != nil {
			return "", v, err
		}
		if v, err := l.verifyTree(ctx, wt, head, label, false); err != nil || v != nil {
			return "", v, err
		}
		status, err := l.gitLit(ctx, wt, "status", "--porcelain", "--", g.Path)
		if err != nil {
			return "", nil, fmt.Errorf("status of %s: %w", g.Path, err)
		}
		if status != "" {
			if head, err = l.commitGenerated(ctx, wt, g); err != nil {
				return "", nil, err
			}
		}
		if v, err := l.verifyTree(ctx, wt, head, label, true); err != nil || v != nil {
			return "", v, err
		}
	}
	return head, nil, nil
}

// commitGenerated commits the regenerated path and returns the new head.
func (l *lander) commitGenerated(ctx context.Context, wt string, g config.Generated) (string, error) {
	if _, err := l.gitLit(ctx, wt, "add", "-A", "--", g.Path); err != nil {
		return "", fmt.Errorf("stage %s: %w", g.Path, err)
	}
	// A tool commit: the gates run next, and global commit hooks must not veto it. LandingKey
	// reaches post-commit, which --no-verify does not skip.
	if _, err := l.gitLit(ctx, wt, "-c", LandingKey+"=true", "commit", "--no-verify", "-m", regenerateSubject+g.Path, "--", g.Path); err != nil {
		return "", fmt.Errorf("commit regenerated %s: %w", g.Path, err)
	}
	head, err := l.git(ctx, wt, "rev-parse", headRef)
	if err != nil {
		return "", fmt.Errorf("resolve head after regenerating %s: %w", g.Path, err)
	}
	return head, nil
}

// verifyTree rejects the task when HEAD is not want or, with clean set, when a tracked file
// differs from HEAD. Untracked build output is fine. label names the command that ran last.
func (l *lander) verifyTree(ctx context.Context, wt, want, label string, clean bool) (*verdict, error) {
	got, err := l.git(ctx, wt, "rev-parse", headRef)
	if err != nil {
		return nil, fmt.Errorf("resolve head after %s: %w", label, err)
	}
	if got != want {
		return treeChanged(label, fmt.Sprintf("moved HEAD from %s to %s", want, got)), nil
	}
	if !clean {
		return nil, nil
	}
	status, err := l.git(ctx, wt, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return nil, fmt.Errorf("status after %s: %w", label, err)
	}
	if status != "" {
		return treeChanged(label, "left tracked files changed:\n"+status), nil
	}
	return nil, nil
}

func treeChanged(label, problem string) *verdict {
	detail := capHead(label+" "+problem, MaxDetailBytes)
	return &verdict{
		state: registry.StateRejected, event: EventRejected, detail: detail,
		fields: map[string]string{
			FieldGate: label, FieldDetail: detail, FieldReasonClass: ClassCheck,
			FieldReason: oneLine(label + " changed the tree"),
		},
	}
}

// runChecks runs every check, journals waived findings and rejects on blocking ones. A check
// that cannot run rejects the task; a cancelled context stops the run.
func (l *lander) runChecks(ctx context.Context, in check.Input) (*verdict, error) {
	var all []check.Finding
	l.waived = nil
	for _, c := range l.o.Checks {
		found, err := c.Run(ctx, in)
		if cerr := ctx.Err(); cerr != nil {
			return nil, fmt.Errorf("check %s: %w", c.Name(), errors.Join(err, cerr))
		}
		if err != nil {
			return checkFailed(c.Name(), err), nil
		}
		if v, err := l.verifyTree(ctx, in.Dir, in.Head, "check "+c.Name(), true); err != nil || v != nil {
			return v, err
		}
		all = append(all, found...)
	}
	for _, f := range all {
		if f.Waived {
			l.waived = append(l.waived, f)
			if err := l.journalWaived(in.Task.ID, f); err != nil {
				return nil, err
			}
		}
	}
	blocking := check.Blocking(all)
	if len(blocking) == 0 {
		return nil, nil
	}
	return blockingVerdict(blocking), nil
}

func checkFailed(name string, err error) *verdict {
	detail := capHead(fmt.Sprintf("check %s could not run: %v", name, err), MaxDetailBytes)
	return &verdict{
		state: registry.StateRejected, event: EventRejected, detail: detail,
		fields: map[string]string{
			FieldCheck: name, FieldDetail: detail, FieldReasonClass: ClassInfra,
			FieldReason: fmt.Sprintf("check %s could not run", name),
		},
	}
}

func (l *lander) journalWaived(task string, f check.Finding) error {
	entry := registry.Entry{Event: EventWaived, Task: task, Fields: map[string]string{
		FieldCheck: f.Check, FieldPath: f.Path, FieldCommit: f.Commit, FieldReason: f.Reason,
	}}
	if err := l.o.Reg.Journal(entry); err != nil {
		return fmt.Errorf("journal %s: %w", EventWaived, err)
	}
	return nil
}

func blockingVerdict(blocking []check.Finding) *verdict {
	lines := make([]string, 0, len(blocking))
	var names []string
	for _, f := range blocking {
		lines = append(lines, findingLine(f))
		if !contains(names, f.Check) {
			names = append(names, f.Check)
		}
	}
	detail := capHead(strings.Join(lines, findingSep), MaxDetailBytes)
	return &verdict{
		state: registry.StateRejected, event: EventRejected, detail: detail,
		fields: map[string]string{
			FieldCheck: strings.Join(names, checkNameSep), FieldDetail: detail, FieldReasonClass: ClassCheck,
			FieldReason: "check failed: " + strings.Join(names, checkNameSep),
		},
	}
}

func findingLine(f check.Finding) string {
	where := f.Path
	if f.Line > 0 {
		where = fmt.Sprintf("%s:%d", f.Path, f.Line)
	}
	return fmt.Sprintf("%s: %s: %s", f.Check, where, f.Detail)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// gatesOrReuse runs the gates of a landing, or skips them when reuse_green is on and a green
// record has exactly this tree, base tip and gate list. Mode off neither reads, writes nor prunes
// records. A record that cannot be written after passing gates is a warning: the landing goes on.
// Lean: Collab.Green.reuse_sound, Collab.Green.off_no_io.
func (l *lander) gatesOrReuse(ctx context.Context, wt string, cfg *config.Config, t registry.Task, baseTip, head string) (*verdict, error) {
	env := green.GateEnv(green.PhaseLand, t.ID, baseTip, head)
	l.reused, l.wouldReuse, l.reuseWhy, l.greenWrite = false, "", "", ""
	gateStart := time.Now()
	defer func() { l.took[FieldGateS] = time.Since(gateStart) }()
	gates, err := l.gates(ctx, wt, cfg, t, baseTip, head)
	if errors.Is(err, config.ErrUnknownGate) {
		return unknownGate(err), nil
	}
	if err != nil {
		return nil, err
	}
	if cfg.ReuseGreen == config.ReuseOff || len(gates) == 0 {
		return l.runGates(ctx, wt, gates, cfg.GateTimeout, head, t.ID, env)
	}
	if !l.pruned {
		green.Open(l.commonDir).Prune(time.Now())
		l.pruned = true
	}
	key, err := greenKey(ctx, l.o.Git, wt, head, baseTip, gates)
	if err != nil {
		return nil, err
	}
	found, err := green.Open(l.commonDir).Has(key)
	if err != nil {
		return nil, fmt.Errorf("look up green record: %w", err)
	}
	if cfg.ReuseGreen == config.ReuseOn && found {
		l.reused = true
		if l.o.OnReuse != nil {
			l.o.OnReuse(GateReuse{Task: t.ID, Record: key.Tree})
		}
		return nil, l.writeReuseLog(t.ID, key.Tree)
	}
	if cfg.ReuseGreen == config.ReuseShadow {
		l.wouldReuse = strconv.FormatBool(found)
	}
	if !found {
		if l.reuseWhy, err = green.Open(l.commonDir).MissReason(key); err != nil {
			return nil, fmt.Errorf("explain green record miss: %w", err)
		}
	}
	v, err := l.runGates(ctx, wt, gates, cfg.GateTimeout, head, t.ID, env)
	if err != nil {
		return nil, err
	}
	if v != nil {
		if l.wouldReuse != "" {
			v.fields[FieldWouldReuse] = l.wouldReuse
		}
		if l.reuseWhy != "" {
			v.fields[FieldWouldReuseWhy] = l.reuseWhy
		}
		return v, nil
	}
	if werr := writeGreen(l.commonDir, key, t.ID, head, green.PhaseLand); werr != nil {
		l.greenWrite = capHead(werr.Error(), MaxDetailBytes)
	}
	return nil, nil
}

// gates returns the commands for t at head: the gates of cfg and the extra gates that t asks
// for or that the changed paths require.
func (l *lander) gates(ctx context.Context, dir string, cfg *config.Config, t registry.Task, baseTip, head string) ([]string, error) {
	changed, err := gitx.ChangedPaths(ctx, l.o.Git, dir, baseTip, head)
	if err != nil {
		return nil, err
	}
	return cfg.GatesFor(t.Gates, changed)
}

// unknownGate rejects a task that asks for a gate that the base config no longer defines.
func unknownGate(err error) *verdict {
	return &verdict{
		state: registry.StateRejected, event: EventRejected, detail: err.Error(),
		fields: map[string]string{FieldDetail: err.Error(), FieldReasonClass: ClassCheck, FieldReason: err.Error()},
	}
}

// greenKey names the green record of the tree at head, built on baseTip.
func greenKey(ctx context.Context, git gitx.Runner, dir, head, baseTip string, gates []string) (green.Key, error) {
	tree, err := git.Run(ctx, dir, "rev-parse", head+"^{tree}")
	if err != nil {
		return green.Key{}, fmt.Errorf("resolve tree of %s: %w", head, err)
	}
	return green.Key{Tree: tree, BaseTip: baseTip, Gates: green.GatesHash(gates)}, nil
}

// writeGreen stores the record of gates that just passed on key.
func writeGreen(commonDir string, key green.Key, task, head, phase string) error {
	rec := green.Record{At: time.Now().UTC(), Task: task, Head: head, Phase: phase}
	if err := green.Open(commonDir).Write(key, rec); err != nil {
		return fmt.Errorf("write green record: %w", err)
	}
	return nil
}

// runGates runs each gate in order and rejects on the first non-zero exit or timeout. The output
// of every gate goes live to the task's gate log. env is added to the environment of each gate.
func (l *lander) runGates(ctx context.Context, wt string, gates []string, limit time.Duration,
	head, id string, env []string,
) (v *verdict, err error) {
	if len(gates) == 0 {
		return nil, nil
	}
	sh := cmdx.WithEnv(l.o.Sh, env)
	logPath, logFile, err := l.openGateLog(id)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, wrap("close "+logPath, logFile.Close())) }()
	for i, gate := range gates {
		if l.o.OnGate != nil {
			l.o.OnGate(GateStart{Task: id, Command: gate, Log: logPath, N: i + 1, Total: len(gates)})
		}
		if _, werr := fmt.Fprintf(logFile, gateLogHeader, i+1, len(gates), gate); werr != nil {
			return nil, fmt.Errorf("write %s: %w", logPath, werr)
		}
		began := time.Now()
		res, timedOut, err := runGate(ctx, sh, wt, gate, limit, logFile)
		// A signal with a live context is the gate's own end; as a run error it would block the queue.
		if signalled(err) && ctx.Err() == nil {
			return rejectedByCommand(gate, "gate killed by a signal: "+gate, res, time.Since(began)), nil
		}
		if err != nil {
			return nil, fmt.Errorf("gate %q: %w", gate, err)
		}
		if timedOut {
			return timedOutVerdict("gate", gate, gate, limit, res, time.Since(began)), nil
		}
		if res.Code != 0 {
			return rejectedByCommand(gate, "gate failed: "+gate, res, time.Since(began)), nil
		}
		if v, err := l.verifyTree(ctx, wt, head, gate, true); err != nil || v != nil {
			return v, err
		}
	}
	return nil, nil
}

// writeReuseLog replaces the gate log of an earlier landing with a note that a record stood in for the gates.
func (l *lander) writeReuseLog(id, tree string) (err error) {
	path, f, err := l.openGateLog(id)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, wrap("close "+path, f.Close())) }()
	if _, werr := fmt.Fprintf(f, gateReuseNote, shortTree(tree)); werr != nil {
		return fmt.Errorf("write %s: %w", path, werr)
	}
	return nil
}

func shortTree(tree string) string {
	if len(tree) > shortTreeLen {
		return tree[:shortTreeLen]
	}
	return tree
}

// gateLogPath is where the output of a task's gates goes.
func (l *lander) gateLogPath(id string) (string, error) {
	dir, err := l.stateDir(logsDir, id)
	if err != nil {
		return "", err
	}
	return dir + gateLogSuffix, nil
}

// openGateLog creates the gate log of a task, empty, so each landing starts a fresh log.
func (l *lander) openGateLog(id string) (string, *os.File, error) {
	path, err := l.gateLogPath(id)
	if err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return "", nil, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, logMode) // #nosec G304 -- stateDir validated the id
	if err != nil {
		return "", nil, fmt.Errorf("open gate log %s: %w", path, err)
	}
	return path, f, nil
}

// runGate runs one gate or regenerate command under the gate timeout, when set, and copies its output to w. timedOut
// is true only when the limit ended the gate; a cancelled parent context stays an error.
func runGate(ctx context.Context, sh cmdx.Runner, wt, gate string, limit time.Duration, w io.Writer) (res cmdx.Result, timedOut bool, err error) {
	gctx := ctx
	if limit > 0 {
		var cancel context.CancelFunc
		gctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	if tee, ok := sh.(cmdx.Tee); ok {
		res, err = tee.RunTee(gctx, wt, gate, w)
	} else {
		res, err = sh.Run(gctx, wt, gate)
		if _, werr := io.WriteString(w, res.Output); werr != nil {
			err = errors.Join(err, werr)
		}
	}
	if ctx.Err() != nil {
		return res, false, errors.Join(err, ctx.Err())
	}
	if limit > 0 && errors.Is(gctx.Err(), context.DeadlineExceeded) {
		return res, true, nil
	}
	return res, false, err
}

func signalled(err error) bool {
	exit, ok := errors.AsType[*exec.ExitError](err)
	return ok && exit.ExitCode() < 0
}

// timedOutVerdict rejects a task whose command ran past limit. kind and command make the text; label names the gate field.
func timedOutVerdict(kind, command, label string, limit time.Duration, res cmdx.Result, elapsed time.Duration) *verdict {
	tail := capTail(res.Output, MaxDetailBytes)
	detail := fmt.Sprintf("%s timed out after %s: %s", kind, limit, command)
	if tail != "" {
		detail += "\n" + tail
	}
	return &verdict{
		state: registry.StateRejected, event: EventRejected, detail: detail,
		fields: map[string]string{
			FieldGate: label, FieldDetail: detail, FieldReasonClass: ClassTimeout,
			FieldReason: oneLine(kind+" timed out: "+command) + ", " + wholeSeconds(elapsed),
		},
	}
}

// Errors of VerifyAhead.
var (
	ErrNoLanding     = errors.New("no landing is in progress")
	ErrNoLandingHead = errors.New("the landing in progress has not made its head yet")
	ErrOwnLanding    = errors.New("the task is the one landing")
)

const (
	// The underscore cannot start a task id, so these trees never clash with a landing tree.
	aheadTreePrefix  = "_ahead-"
	verifyTreePrefix = "_verify-"
	detailConflict   = "conflicts with the landing in progress"
	refsHeads        = "refs/heads/"
)

// VerifyOptions configures Verify and VerifyAhead.
type VerifyOptions struct {
	Git gitx.Runner
	Sh  cmdx.Runner
	Reg registry.Registry
	// Cfg is the base-branch config that Verify reads gates from; VerifyAhead loads it at the landing head.
	Cfg *config.Config
	// OnGate is called as each gate starts.
	OnGate func(GateStart)
	// Dir is the worktree whose HEAD Verify checks, in a checkout of its own; VerifyAhead builds its own.
	Dir       string
	CommonDir string
	// BaseTip is the base branch tip that Dir is built on; VerifyAhead uses the landing head instead.
	BaseTip string
	// Phase is the COLLAB_PHASE value of the gates.
	Phase  string
	Checks []check.Check
	Task   registry.Task
	// SkipRecorded ends the run with VerifyResult.Recorded set when a green record of the key exists, before any gate.
	SkipRecorded bool
}

// VerifyResult is the outcome of Verify.
type VerifyResult struct {
	Key     green.Key
	Head    string // commit the checks and gates ran on
	BaseTip string // base tip the record is keyed on
	Detail  string // why the checks or gates failed
	Green   bool
	// Recorded is true when SkipRecorded found a green record, so nothing ran.
	Recorded bool
}

// AheadResult is the outcome of VerifyAhead.
type AheadResult struct {
	VerifyResult
	// Conflict is true when the task does not rebase onto the landing head.
	Conflict bool
}

// Verify runs the checks and gates of a landing on a clean, detached checkout of the HEAD of the
// worktree Dir, and writes a green record on success. The checkout is removed afterwards. Ignored
// files of Dir are absent there, so a record never rests on files that the commit does not hold.
// A failed check or gate is a result, not an error.
// Lean: Collab.Green.record_sound.
func Verify(ctx context.Context, o VerifyOptions) (res VerifyResult, err error) {
	l := verifier(o)
	head, err := l.git(ctx, o.Dir, "rev-parse", headRef)
	if err != nil {
		return VerifyResult{}, fmt.Errorf("resolve head: %w", err)
	}
	wt, err := l.addVerifyTree(ctx, o.Task, head)
	if wt != "" {
		defer func() {
			if rerr := l.removeLandTree(context.WithoutCancel(ctx), wt); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}()
	}
	if err != nil {
		return VerifyResult{}, err
	}
	return l.verifyAt(ctx, o, wt, o.BaseTip)
}

// addVerifyTree creates the throwaway worktree of head. A non-empty path must be removed even when
// the error is set.
func (l *lander) addVerifyTree(ctx context.Context, t registry.Task, head string) (string, error) {
	if err := registry.ValidID(t.ID); err != nil {
		return "", err
	}
	return l.addDetachedTree(ctx, verifyTreePrefix+t.ID, head)
}

// addDetachedTree creates a detached worktree named name under the landing root, replacing a stale one.
func (l *lander) addDetachedTree(ctx context.Context, name, rev string) (string, error) {
	root, err := EnsureLandRoot(ctx, l.o.Git, l.commonDir)
	if err != nil {
		return "", err
	}
	wt := filepath.Join(root, name)
	// Hold first: another run can be working in a tree of this name.
	if err = l.hold(wt); err != nil {
		return "", err
	}
	if err = l.clearLandTree(ctx, wt); err != nil {
		return wt, fmt.Errorf("clear stale worktree %s: %w", name, err)
	}
	if _, err = l.git(ctx, l.commonDir, "worktree", "add", "--detach", wt, rev); err != nil {
		return wt, fmt.Errorf("add worktree %s: %w", name, err)
	}
	return wt, nil
}

func verifier(o VerifyOptions) *lander {
	return &lander{
		commonDir: o.CommonDir, base: o.Task.Base,
		o: Options{Git: o.Git, Sh: o.Sh, Reg: o.Reg, Checks: o.Checks, OnGate: o.OnGate},
	}
}

// verifyAt checks the HEAD of dir against baseTip and records the result.
func (l *lander) verifyAt(ctx context.Context, o VerifyOptions, dir, baseTip string) (VerifyResult, error) {
	head, err := l.git(ctx, dir, "rev-parse", headRef)
	if err != nil {
		return VerifyResult{}, fmt.Errorf("resolve head: %w", err)
	}
	res := VerifyResult{Head: head, BaseTip: baseTip}
	gates, err := l.gates(ctx, dir, o.Cfg, o.Task, baseTip, head)
	if err != nil {
		return res, err
	}
	if o.SkipRecorded {
		if res.Key, res.Recorded, err = l.recordedKey(ctx, dir, head, baseTip, gates); err != nil || res.Recorded {
			return res, err
		}
	}
	tasks, err := l.o.Reg.List()
	if err != nil {
		return res, fmt.Errorf("list tasks: %w", err)
	}
	in := check.Input{
		Config: o.Cfg, Dir: dir, CommonDir: l.commonDir, BaseSHA: o.Task.BaseSHA,
		BaseTip: baseTip, Head: head, Task: o.Task, Others: registry.Claims(tasks, o.Task.ID),
	}
	v, err := l.runChecks(ctx, in)
	if err == nil && v == nil {
		v, err = l.runGates(ctx, dir, gates, o.Cfg.GateTimeout, head, o.Task.ID, green.GateEnv(o.Phase, o.Task.ID, baseTip, head))
	}
	if err != nil {
		return res, err
	}
	if v != nil {
		res.Detail = v.detail
		return res, nil
	}
	if res.Key, err = greenKey(ctx, l.o.Git, dir, head, baseTip, gates); err != nil {
		return res, err
	}
	if err = writeGreen(l.commonDir, res.Key, o.Task.ID, head, o.Phase); err != nil {
		return res, err
	}
	entry := registry.Entry{Event: green.EventVerified, Task: o.Task.ID, Fields: map[string]string{
		FieldHead: head, FieldBaseTip: baseTip, FieldPhase: o.Phase,
	}}
	if err = l.o.Reg.Journal(entry); err != nil {
		return res, fmt.Errorf("journal %s: %w", green.EventVerified, err)
	}
	res.Green = true
	return res, nil
}

// recordedKey returns the green key of the tree at head and whether a record of it exists.
func (l *lander) recordedKey(ctx context.Context, dir, head, baseTip string, gates []string) (green.Key, bool, error) {
	key, err := greenKey(ctx, l.o.Git, dir, head, baseTip, gates)
	if err != nil {
		return key, false, err
	}
	found, err := green.Open(l.commonDir).Has(key)
	if err != nil {
		return key, false, fmt.Errorf("look up green record: %w", err)
	}
	return key, found, nil
}

// VerifyAhead verifies the task as it would be after the landing in progress. It rebases the task
// tip onto the head named in the landing marker, in a throwaway worktree, and runs the checks and
// gates there. The record is keyed on that head as the base tip. If the landing ahead fails, the
// base never reaches that head, so no later landing computes this key and the record stays unused.
// Lean: Collab.Green.ahead_unmatched_when_landing_fails.
func VerifyAhead(ctx context.Context, o VerifyOptions) (res AheadResult, err error) {
	cur, ok, err := ReadCurrent(o.CommonDir)
	switch {
	case err != nil:
		return res, err
	case !ok:
		return res, ErrNoLanding
	case !cur.Alive():
		return res, fmt.Errorf("%w: the marker of task %s is stale, its process %d is gone", ErrNoLanding, cur.Task, cur.PID)
	case cur.Head == "":
		return res, ErrNoLandingHead
	case cur.Task == o.Task.ID:
		return res, fmt.Errorf("%w: %s", ErrOwnLanding, o.Task.ID)
	}
	return verifyAheadOn(ctx, o, cur.Head)
}

// verifyAheadOn verifies the task rebased onto head, a head that a landing in progress made.
func verifyAheadOn(ctx context.Context, o VerifyOptions, head string) (res AheadResult, err error) {
	cfg, err := config.LoadRef(ctx, o.Git, o.CommonDir, head)
	if err != nil {
		return res, fmt.Errorf("load config at %s: %w", head, err)
	}
	o.Cfg = cfg
	l := verifier(o)
	wt, mergeBase, err := l.addAheadTree(ctx, o.Task)
	if wt != "" {
		defer func() {
			if rerr := l.removeLandTree(context.WithoutCancel(ctx), wt); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}()
	}
	if err != nil {
		return res, err
	}
	conflict, err := l.rebaseAhead(ctx, wt, head, mergeBase)
	if err != nil {
		return res, err
	}
	if conflict {
		res.Conflict, res.Detail = true, detailConflict
		return res, nil
	}
	res.VerifyResult, err = l.verifyAt(ctx, o, wt, head)
	return res, err
}

// addAheadTree creates the throwaway worktree of the task tip and returns the merge base of the
// tip and the base branch. A non-empty path must be removed even when the error is set.
func (l *lander) addAheadTree(ctx context.Context, t registry.Task) (wt, mergeBase string, err error) {
	if err = registry.ValidID(t.ID); err != nil {
		return "", "", err
	}
	tip, err := l.git(ctx, l.commonDir, "rev-parse", "--verify", refsHeads+t.Branch)
	if err != nil {
		return "", "", fmt.Errorf("resolve %s: %w", t.Branch, err)
	}
	baseTip, err := l.git(ctx, l.commonDir, "rev-parse", "--verify", refsHeads+t.Base)
	if err != nil {
		return "", "", fmt.Errorf("resolve base %s: %w", t.Base, err)
	}
	if mergeBase, err = l.git(ctx, l.commonDir, "merge-base", tip, baseTip); err != nil {
		return "", "", fmt.Errorf("find merge base of %s and %s: %w", t.Branch, t.Base, err)
	}
	wt, err = l.addDetachedTree(ctx, aheadTreePrefix+t.ID, tip)
	if err != nil {
		return wt, "", err
	}
	return wt, mergeBase, nil
}

// rebaseAhead replays the task commits onto head. It reports a conflict and aborts the rebase.
func (l *lander) rebaseAhead(ctx context.Context, wt, head, mergeBase string) (conflict bool, err error) {
	_, rerr := l.rebaseCmd(ctx, wt, "rebase", "--no-autostash", "--onto", head, mergeBase)
	if rerr == nil {
		return false, nil
	}
	files, uerr := l.unmerged(ctx, wt)
	aerr := l.abortRebase(ctx, wt)
	if uerr != nil || aerr != nil {
		return false, errors.Join(rerr, uerr, aerr)
	}
	if len(files) == 0 {
		return false, fmt.Errorf("rebase onto %s failed without a conflict: %w", head, rerr)
	}
	return true, nil
}
