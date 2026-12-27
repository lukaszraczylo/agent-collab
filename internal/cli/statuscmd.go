package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/audit"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	tabPad      = 2
	hoursPerDay = 24
	jsonIndent  = "  "
)

// statusTask is the JSON shape of one task in `collab status --json`.
type statusTask struct {
	ID       string   `json:"id"`
	State    string   `json:"state"`
	Owner    string   `json:"owner"`
	Branch   string   `json:"branch"`
	Base     string   `json:"base"`
	Worktree string   `json:"worktree"`
	Detail   string   `json:"detail,omitempty"`
	Scope    []string `json:"scope"`
	// Gates lists the extra gates that the task asks for; gate_paths can require more.
	Gates []string `json:"gates,omitempty"`
	// Waived lists the revert-guard findings that the journal records as waived for the task.
	Waived         []statusWaiver `json:"waived,omitempty"`
	AgeSeconds     int64          `json:"age_seconds"`
	AllowProtected bool           `json:"allow_protected,omitempty"`
}

// statusWaiver is one waived revert-guard finding of a task.
type statusWaiver struct {
	Commit string `json:"commit"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// statusLanding is the landing in progress, from the marker the land run writes.
type statusLanding struct {
	Task           string `json:"task"`
	Phase          string `json:"phase"`
	ElapsedSeconds int64  `json:"elapsed_seconds"`
	// Stale is true when the process that wrote the marker is gone.
	Stale bool `json:"stale,omitempty"`
}

type statusReport struct {
	Landing      *statusLanding `json:"landing,omitempty"`
	Warnings     []string       `json:"config_warnings,omitempty"`
	Tasks        []statusTask   `json:"tasks"`
	Queue        []string       `json:"queue"`
	Unjournalled []audit.Commit `json:"unjournalled_commits"`
}

// stateLanding is the status shown for a queued task whose landing runs now.
const stateLanding = "landing"

func (a *app) statusCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("status")
	asJSON := fs.Bool("json", false, "print one JSON object")
	all := fs.Bool("all", false, "include landed and abandoned tasks")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return a.usageError("status takes no arguments")
	}
	s, err := a.open(ctx)
	if err != nil {
		return a.fail(err)
	}
	if _, err := a.reapOffers(ctx, s.repo.CommonDir); err != nil {
		a.warn(err)
	}
	tasks, unreadable, err := s.reg.Scan()
	if err != nil {
		return a.fail(fmt.Errorf("scan tasks: %w", err))
	}
	for _, u := range unreadable {
		a.printf(a.env.Stderr, "%sunreadable task file %s: %s\n", warnPrefix, u.Path, oneLine(u.Err.Error()))
	}
	entries, err := s.reg.Entries()
	if err != nil {
		return a.fail(fmt.Errorf("read journal: %w", err))
	}
	rep := a.buildStatus(tasks, entries, *all)
	rep.Warnings = s.cfg.Warnings
	a.applyLanding(&rep, s.repo.CommonDir)
	rep.Unjournalled = a.auditBase(ctx, s.reg, s.repo.CommonDir, tasks)
	if *asJSON {
		return a.printJSON(rep)
	}
	a.printStatus(rep)
	return ExitOK
}

func (a *app) buildStatus(tasks []registry.Task, entries []registry.Entry, all bool) statusReport {
	rep := statusReport{Tasks: []statusTask{}, Queue: []string{}, Unjournalled: []audit.Commit{}}
	now := a.env.Now()
	for _, t := range tasks {
		if !all && !t.State.Live() {
			continue
		}
		sc := t.Scope
		if sc == nil {
			sc = []string{}
		}
		rep.Tasks = append(rep.Tasks, statusTask{
			ID: t.ID, State: string(t.State), Owner: t.Owner, Branch: t.Branch, Base: t.Base, Worktree: t.Worktree,
			Detail: t.Detail, Scope: sc, Gates: t.Gates, AgeSeconds: int64(now.Sub(t.CreatedAt) / time.Second),
			AllowProtected: t.AllowProtected, Waived: waivedOf(entries, t.ID),
		})
	}
	for _, t := range registry.Queued(tasks) {
		rep.Queue = append(rep.Queue, t.ID)
	}
	return rep
}

// waivedOf returns the waived findings that the journal holds for the task.
func waivedOf(entries []registry.Entry, id string) []statusWaiver {
	var out []statusWaiver
	for _, e := range entries {
		if e.Event == queue.EventWaived && e.Task == id {
			out = append(out, statusWaiver{
				Commit: e.Fields[queue.FieldCommit], Path: e.Fields[queue.FieldPath], Reason: e.Fields[queue.FieldReason],
			})
		}
	}
	return out
}

// applyLanding adds the landing marker to the report and shows the landing task as such. A
// marker whose land process is gone, or that cannot be read, is reported as stale and changes no task.
func (a *app) applyLanding(rep *statusReport, commonDir string) {
	cur, ok, err := queue.ReadCurrent(commonDir)
	if err != nil {
		a.printf(a.env.Stderr, "%sunreadable landing marker: %s\n", warnPrefix, oneLine(err.Error()))
		rep.Landing = &statusLanding{Stale: true}
		return
	}
	if !ok {
		return
	}
	rep.Landing = &statusLanding{
		Task: cur.Task, Phase: cur.Phase, ElapsedSeconds: int64(a.env.Now().Sub(cur.Started) / time.Second),
		Stale: !cur.Alive(),
	}
	if rep.Landing.Stale {
		return
	}
	for i := range rep.Tasks {
		if rep.Tasks[i].ID == cur.Task && rep.Tasks[i].State == string(registry.StateQueued) {
			rep.Tasks[i].State = stateLanding
		}
	}
}

func (a *app) printJSON(rep statusReport) int {
	data, err := json.MarshalIndent(rep, "", jsonIndent)
	if err != nil {
		return a.fail(fmt.Errorf("encode status: %w", err))
	}
	a.printf(a.env.Stdout, "%s\n", data)
	return ExitOK
}

func (a *app) printStatus(rep statusReport) {
	w := a.env.Stdout
	for _, warning := range rep.Warnings {
		a.printf(w, "%s%s\n", warnPrefix, warning)
	}
	if len(rep.Tasks) == 0 {
		a.printf(w, "no tasks\n")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, tabPad, ' ', 0)
		a.printf(tw, "TASK\tSTATE\tOWNER\tAGE\tBASE\tSCOPE\n")
		for _, t := range rep.Tasks {
			age := formatAge(time.Duration(t.AgeSeconds) * time.Second)
			a.printf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.State, t.Owner, age, t.Base, strings.Join(t.Scope, ", "))
		}
		if err := tw.Flush(); err != nil {
			a.printf(a.env.Stderr, "%s%v\n", warnPrefix, err)
		}
		a.printTaskFlags(rep.Tasks)
		for _, t := range rep.Tasks {
			if t.Detail != "" && (t.State == string(registry.StateConflict) || t.State == string(registry.StateRejected)) {
				a.printf(w, "\n%s: %s\n", t.ID, t.State)
				for l := range strings.SplitSeq(strings.TrimRight(t.Detail, "\n"), "\n") {
					a.printf(w, "%s%s\n", detailIndent, l)
				}
			}
		}
	}
	if l := rep.Landing; l != nil {
		elapsed := formatAge(time.Duration(l.ElapsedSeconds) * time.Second)
		switch {
		case l.Stale && l.Task == "":
			a.printf(w, "\nstale landing marker: unreadable; no land run holds it\n")
		case l.Stale:
			a.printf(w, "\nstale landing marker: %s, %s, %s ago; no land run holds it\n", l.Task, l.Phase, elapsed)
		default:
			a.printf(w, "\nlanding: %s, %s, %s\n", l.Task, l.Phase, elapsed)
		}
	}
	a.printf(w, "\nqueue:")
	if len(rep.Queue) == 0 {
		a.printf(w, " empty\n")
	} else {
		a.printf(w, "\n")
		for i, id := range rep.Queue {
			a.printf(w, "  %d. %s\n", i+1, id)
		}
	}
	if n := len(rep.Unjournalled); n > 0 {
		a.printf(w, "\n%s\n", unjournalledLine(n))
	}
}

// printTaskFlags prints a line per protected-path approval and per waived finding, under the table.
func (a *app) printTaskFlags(tasks []statusTask) {
	for _, t := range tasks {
		if len(t.Gates) > 0 {
			a.printf(a.env.Stdout, "%s: extra gates %s\n", t.ID, strings.Join(t.Gates, scopeListSep))
		}
		if t.AllowProtected {
			a.printf(a.env.Stdout, "%s: allow-protected set\n", t.ID)
		}
		for _, w := range t.Waived {
			a.printf(a.env.Stdout, "%s: waived %s at %s: %s\n", t.ID, w.Path, short(w.Commit), w.Reason)
		}
	}
}

func formatAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < hoursPerDay*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(hoursPerDay*time.Hour)))
	}
}
