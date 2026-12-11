package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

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

type statusReport struct {
	Tasks []statusTask `json:"tasks"`
	Queue []string     `json:"queue"`
}

func (a *app) statusCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("status", "[--json] [--all]")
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
	tasks, err := s.reg.List()
	if err != nil {
		return a.fail(fmt.Errorf("list tasks: %w", err))
	}
	rep := a.buildStatus(tasks, *all)
	if *asJSON {
		return a.printJSON(rep)
	}
	a.printStatus(rep)
	return ExitOK
}

func (a *app) buildStatus(tasks []registry.Task, all bool) statusReport {
	rep := statusReport{Tasks: []statusTask{}, Queue: []string{}}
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
	a.printf(w, "\nqueue:")
	if len(rep.Queue) == 0 {
		a.printf(w, " empty\n")
		return
	}
	a.printf(w, "\n")
	for i, id := range rep.Queue {
		a.printf(w, "  %d. %s\n", i+1, id)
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
