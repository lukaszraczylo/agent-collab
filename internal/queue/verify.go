package queue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	logsDir       = "logs"
	gateLogSuffix = ".log"
	gateLogHeader = "== gate %d/%d: %s ==\n"
	logMode       = 0o600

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
		if v, err := l.runRegenerate(ctx, wt, g); err != nil || v != nil {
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
	// A tool commit: the gates run next, and global commit hooks must not veto it.
	if _, err := l.gitLit(ctx, wt, "commit", "--no-verify", "-m", regenerateSubject+g.Path, "--", g.Path); err != nil {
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
		fields: map[string]string{FieldGate: label, FieldDetail: detail},
	}
}

// runChecks runs every check, journals waived findings and rejects on blocking ones. A check
// that cannot run rejects the task; a cancelled context stops the run.
func (l *lander) runChecks(ctx context.Context, in check.Input) (*verdict, error) {
	var all []check.Finding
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
		fields: map[string]string{FieldCheck: name, FieldDetail: detail},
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
		fields: map[string]string{FieldCheck: strings.Join(names, checkNameSep), FieldDetail: detail},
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

// runGates runs each gate in order and rejects on the first non-zero exit or timeout. The output
// of every gate goes live to the task's gate log.
func (l *lander) runGates(ctx context.Context, wt string, cfg *config.Config, head, id string) (v *verdict, err error) {
	if len(cfg.Gates) == 0 {
		return nil, nil
	}
	logPath, logFile, err := l.openGateLog(id)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, wrap("close "+logPath, logFile.Close())) }()
	for i, gate := range cfg.Gates {
		if l.o.OnGate != nil {
			l.o.OnGate(GateStart{Task: id, Command: gate, Log: logPath, N: i + 1, Total: len(cfg.Gates)})
		}
		if _, werr := fmt.Fprintf(logFile, gateLogHeader, i+1, len(cfg.Gates), gate); werr != nil {
			return nil, fmt.Errorf("write %s: %w", logPath, werr)
		}
		res, timedOut, err := l.runGate(ctx, wt, gate, cfg.GateTimeout, logFile)
		if err != nil {
			return nil, fmt.Errorf("gate %q: %w", gate, err)
		}
		if timedOut {
			return gateTimedOut(gate, cfg.GateTimeout, res), nil
		}
		if res.Code != 0 {
			return rejectedByCommand(gate, res), nil
		}
		if v, err := l.verifyTree(ctx, wt, head, gate, true); err != nil || v != nil {
			return v, err
		}
	}
	return nil, nil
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

// runGate runs one gate under the gate timeout, when set, and copies its output to w. timedOut
// is true only when the limit ended the gate; a cancelled parent context stays an error.
func (l *lander) runGate(ctx context.Context, wt, gate string, limit time.Duration, w io.Writer) (res cmdx.Result, timedOut bool, err error) {
	gctx := ctx
	if limit > 0 {
		var cancel context.CancelFunc
		gctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	if tee, ok := l.o.Sh.(cmdx.Tee); ok {
		res, err = tee.RunTee(gctx, wt, gate, w)
	} else {
		res, err = l.o.Sh.Run(gctx, wt, gate)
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

func gateTimedOut(gate string, limit time.Duration, res cmdx.Result) *verdict {
	tail := capTail(res.Output, MaxDetailBytes)
	detail := fmt.Sprintf("gate timed out after %s: %s", limit, gate)
	if tail != "" {
		detail += "\n" + tail
	}
	return &verdict{
		state: registry.StateRejected, event: EventRejected, detail: detail,
		fields: map[string]string{FieldGate: gate, FieldDetail: detail},
	}
}
