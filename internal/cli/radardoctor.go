package cli

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/doctor"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/radar"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func (a *app) radarCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("radar")
	quiet := fs.Bool("quiet", false, "print only conflicts, to stderr; ignore every error")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return a.usageError("radar takes no arguments")
	}
	if *quiet && a.landing(ctx) {
		return ExitOK
	}
	rep, err := a.scan(ctx)
	if *quiet {
		if err == nil && len(rep.Pairs) > 0 {
			a.printRadar(a.env.Stderr, rep)
		}
		return ExitOK
	}
	if err != nil {
		return a.fail(err)
	}
	a.printRadar(a.env.Stdout, rep)
	return ExitOK
}

// landing reports a commit of a rebase that land runs, where the post-commit radar only costs time.
func (a *app) landing(ctx context.Context) bool {
	out, err := a.env.Git.Run(ctx, a.env.Dir, "config", "--type=bool", "--get", queue.LandingKey)
	return err == nil && strings.TrimSpace(out) == "true"
}

func (a *app) scan(ctx context.Context) (radar.Report, error) {
	s, err := a.open(ctx)
	if err != nil {
		return radar.Report{}, err
	}
	tasks, err := s.reg.List()
	if err != nil {
		return radar.Report{}, fmt.Errorf("list tasks: %w", err)
	}
	base := registry.PinnedBase(tasks)
	if base == "" {
		base = s.cfg.Base // no live task: nothing to scan
	}
	rep, err := radar.Scan(ctx, a.env.Git, a.env.Dir, base, tasks)
	if err != nil {
		return radar.Report{}, fmt.Errorf("scan: %w", err)
	}
	return rep, nil
}

func (a *app) printRadar(w interface{ Write([]byte) (int, error) }, rep radar.Report) {
	if len(rep.Pairs) == 0 {
		a.printf(w, "no conflicting pairs\n")
	}
	for _, p := range rep.Pairs {
		a.printf(w, "conflict: %s and %s: %s\n", p.A, p.B, strings.Join(p.Files, ", "))
	}
	for _, l := range rep.Lags {
		a.printf(w, "lag: %s is %d commit(s) behind the base, %d touch its scope\n", l.Task, l.Behind, l.Touching)
	}
}

func (a *app) doctorCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("doctor")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return a.usageError("doctor takes no arguments")
	}
	s, err := a.open(ctx)
	if err != nil {
		return a.fail(err)
	}
	findings, err := doctor.Inspect(ctx, a.env.Git, s.reg, s.repo, doctor.WithClock(a.env.Now), doctor.WithBase(s.cfg.Base))
	if err != nil {
		return a.fail(err)
	}
	if a.optedIn(ctx, s) {
		defer a.printf(a.env.Stdout, "%s\n", claudeHookNote)
	}
	if len(findings) == 0 {
		a.printf(a.env.Stdout, "no findings\n")
		return ExitOK
	}
	var buf bytes.Buffer
	for _, f := range findings {
		a.printf(&buf, "%s: %s: %s\n", f.Kind, f.Subject, f.Detail)
		if cmd := doctor.Remedy(f); cmd != "" {
			a.printf(&buf, "  fix: %s\n", cmd)
		}
	}
	a.printf(a.env.Stdout, "%s", buf.String())
	a.printf(a.env.Stdout, "%d finding(s); collab doctor removes nothing\n", len(findings))
	return ExitIncomplete
}

const claudeHookNote = "note: collab cannot check the Claude Code PreToolUse hook from here; " +
	"run `collab check-write <path>` in a task worktree to see what it would answer"

// optedIn reports whether the base branch that tasks use holds a .collab.yaml.
func (a *app) optedIn(ctx context.Context, s session) bool {
	tasks, _, err := s.reg.Scan()
	if err != nil {
		return false
	}
	base := registry.PinnedBase(tasks)
	if base == "" {
		base = s.cfg.Base
	}
	return doctor.OptedIn(ctx, a.env.Git, s.repo.CommonDir, base)
}
