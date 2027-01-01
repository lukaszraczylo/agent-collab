// Package audit finds commits that reached the base branch outside collab land while a task was live.
package audit

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	headsPrefix = "refs/heads/"
	fieldSep    = "\x1f"
	lineSep     = "\n"
	logFormat   = "--format=%H" + fieldSep + "%P" + fieldSep + "%s"
	logFields   = 3
	rangeSep    = ".."
)

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

// ValidSHA reports whether s is a full lowercase object name, safe to pass to git as a revision.
func ValidSHA(s string) bool { return shaPattern.MatchString(s) }

// Commit is a first-parent commit on the base branch that no landing recorded.
type Commit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
	Merge   bool   `json:"merge"`
}

// Unjournalled returns the commits that tasks live now saw arrive on the base branch without a
// landing or a landing intent in the journal. A commit that several tasks saw appears once.
// Commits from before a task started are never reported.
func Unjournalled(ctx context.Context, git gitx.Runner, dir string, tasks []registry.Task, entries []registry.Entry) ([]Commit, error) {
	a := &auditor{git: git, dir: dir, journalled: journalledRanges(entries), seen: map[string]bool{},
		exists: map[string]bool{}, listed: map[span]bool{}}
	for _, t := range tasks {
		if !t.State.Live() || t.Base == "" || !ValidSHA(t.BaseSHA) {
			continue
		}
		if err := a.task(ctx, t); err != nil {
			return nil, err
		}
	}
	return a.found, nil
}

type span struct {
	from, to string
}

type auditor struct {
	git        gitx.Runner
	covered    map[span]map[string]bool
	seen       map[string]bool
	exists     map[string]bool // base branch name to whether it resolves
	listed     map[span]bool   // ranges already audited, as base SHA to base name
	dir        string
	journalled []span
	found      []Commit
}

func (a *auditor) task(ctx context.Context, t registry.Task) error {
	// Tasks that started at one commit of one base see the same commits.
	since := span{from: t.BaseSHA, to: t.Base}
	if a.listed[since] {
		return nil
	}
	ref := headsPrefix + t.Base
	exists, err := a.resolves(ctx, t)
	if err != nil || !exists {
		return err
	}
	out, err := a.git.Run(ctx, a.dir, "log", "--first-parent", "--reverse", logFormat, t.BaseSHA+rangeSep+ref)
	if err != nil {
		return fmt.Errorf("list base commits since %s: %w", t.ID, err)
	}
	a.listed[since] = true
	commits := parseLog(out)
	if len(commits) == 0 {
		return nil
	}
	onBase := make(map[string]bool, len(commits))
	for _, c := range commits {
		onBase[c.SHA] = true
	}
	covered, err := a.coveredBy(ctx, onBase)
	if err != nil {
		return err
	}
	for _, c := range commits {
		if !covered[c.SHA] && !a.seen[c.SHA] {
			a.seen[c.SHA] = true
			a.found = append(a.found, c)
		}
	}
	return nil
}

// resolves reports whether the base branch of t exists, and asks git once for each base.
func (a *auditor) resolves(ctx context.Context, t registry.Task) (bool, error) {
	if exists, ok := a.exists[t.Base]; ok {
		return exists, nil
	}
	_, err := a.git.Run(ctx, a.dir, "rev-parse", "--verify", "--quiet", headsPrefix+t.Base+"^{commit}")
	if err != nil && gitx.ExitCode(err) != 1 {
		return false, fmt.Errorf("resolve base %s of %s: %w", t.Base, t.ID, err)
	}
	a.exists[t.Base] = err == nil
	return err == nil, nil
}

// coveredBy expands the journalled ranges whose head is on the base, one rev-list for each range.
func (a *auditor) coveredBy(ctx context.Context, onBase map[string]bool) (map[string]bool, error) {
	covered := map[string]bool{}
	for _, s := range a.journalled {
		if !onBase[s.to] {
			continue
		}
		if a.covered == nil {
			a.covered = map[span]map[string]bool{}
		}
		set, ok := a.covered[s]
		if !ok {
			out, err := a.git.Run(ctx, a.dir, "rev-list", "--first-parent", s.from+rangeSep+s.to)
			if err != nil {
				return nil, fmt.Errorf("list landed range %s: %w", s.from+rangeSep+s.to, err)
			}
			set = map[string]bool{}
			for sha := range strings.SplitSeq(out, lineSep) {
				set[sha] = true
			}
			a.covered[s] = set
		}
		for sha := range set {
			covered[sha] = true
		}
	}
	return covered, nil
}

// journalledRanges lists the base_before..head ranges of landed and landing-intent entries.
// A no-op landing, with equal ends, covers nothing.
func journalledRanges(entries []registry.Entry) []span {
	var out []span
	seen := map[span]bool{}
	for _, e := range entries {
		if e.Event != queue.EventLanded && e.Event != queue.EventLandingIntent {
			continue
		}
		s := span{from: e.Fields[queue.FieldBaseBefore], to: e.Fields[queue.FieldHead]}
		if s.from == s.to || !ValidSHA(s.from) || !ValidSHA(s.to) || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func parseLog(out string) []Commit {
	var commits []Commit
	for line := range strings.SplitSeq(out, lineSep) {
		parts := strings.SplitN(line, fieldSep, logFields)
		if len(parts) != logFields {
			continue
		}
		commits = append(commits, Commit{SHA: parts[0], Subject: parts[2], Merge: len(strings.Fields(parts[1])) > 1})
	}
	return commits
}
