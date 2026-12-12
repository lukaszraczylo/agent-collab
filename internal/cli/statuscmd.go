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
	ID         string   `json:"id"`
	State      string   `json:"state"`
	Owner      string   `json:"owner"`
	Branch     string   `json:"branch"`
	Base       string   `json:"base"`
	Worktree   string   `json:"worktree"`
	Detail     string   `json:"detail,omitempty"`
	Scope      []string `json:"scope"`
	AgeSeconds int64    `json:"age_seconds"`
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
	tasks, unreadable, err := s.reg.Scan()
	if err != nil {
		return a.fail(fmt.Errorf("scan tasks: %w", err))
	}
	for _, u := range unreadable {
		a.printf(a.env.Stderr, "%sunreadable task file %s: %s\n", warnPrefix, u.Path, oneLine(u.Err.Error()))
	}
	rep := a.buildStatus(tasks, *all)
	a.applyLanding(&rep, s.repo.CommonDir)
	rep.Unjournalled = a.auditBase(ctx, s.reg, s.repo.CommonDir, tasks)
	if *asJSON {
		return a.printJSON(rep)
	}
	a.printStatus(rep)
	return ExitOK
}

func (a *app) buildStatus(tasks []registry.Task, all bool) statusReport {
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
			Detail: t.Detail, Scope: sc, AgeSeconds: int64(now.Sub(t.CreatedAt) / time.Second),
		})
	}
	for _, t := range registry.Queued(tasks) {
		rep.Queue = append(rep.Queue, t.ID)
	}
	return rep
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
