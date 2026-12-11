package queue

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	regenerateSubject = "chore: regenerate "
	findingSep        = "\n"
	checkNameSep      = ", "
)

// regenerate reruns every generated command and commits the paths it changed.
func (l *lander) regenerate(ctx context.Context, wt string, cfg *config.Config) (*verdict, error) {
	for _, g := range cfg.Generated {
		if v, err := l.runRegenerate(ctx, wt, g); err != nil || v != nil {
			return v, err
		}
		status, err := l.git(ctx, wt, "status", "--porcelain", "--", g.Path)
		if err != nil {
			return nil, fmt.Errorf("status of %s: %w", g.Path, err)
		}
		if status == "" {
			continue
		}
		if _, err := l.git(ctx, wt, "add", "-A", "--", g.Path); err != nil {
			return nil, fmt.Errorf("stage %s: %w", g.Path, err)
		}
		// A tool commit: the gates run next, and global commit hooks must not veto it.
		if _, err := l.git(ctx, wt, "commit", "--no-verify", "-m", regenerateSubject+g.Path, "--", g.Path); err != nil {
			return nil, fmt.Errorf("commit regenerated %s: %w", g.Path, err)
		}
	}
	return nil, nil
}

// runChecks runs every check, journals waived findings and rejects on blocking ones.
func (l *lander) runChecks(ctx context.Context, in check.Input) (*verdict, error) {
	var all []check.Finding
	for _, c := range l.o.Checks {
		found, err := c.Run(ctx, in)
		if err != nil {
			return nil, fmt.Errorf("check %s: %w", c.Name(), err)
		}
		all = append(all, found...)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("checks: %w", err)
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

// runGates runs each gate in order and rejects on the first non-zero exit.
func (l *lander) runGates(ctx context.Context, wt string, cfg *config.Config) (*verdict, error) {
	for _, gate := range cfg.Gates {
		res, err := l.o.Sh.Run(ctx, wt, gate)
		if err != nil {
			return nil, fmt.Errorf("gate %q: %w", gate, err)
		}
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("gate %q: %w", gate, err)
		}
		if res.Code != 0 {
			return rejectedByCommand(gate, res), nil
		}
	}
	return nil, nil
}
