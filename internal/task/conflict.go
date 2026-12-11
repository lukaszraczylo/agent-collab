package task

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	exitBadRevision = 128
	logFormat       = "--format=%H%x00%s"
	logFieldSep     = "\x00"
)

// CommitInfo is a base commit; Task is the task that landed it, empty when unknown.
type CommitInfo struct {
	SHA     string
	Subject string
	Task    string
}

// FileContext lists the base-side commits that touched a conflicted path.
type FileContext struct {
	Path    string
	Commits []CommitInfo
}

type landedRange struct {
	task, before, after string
}

// conflictContext lists, per unmerged path, the base commits since the task started, newest first.
func (d Deps) conflictContext(ctx context.Context, t registry.Task, base string, paths []string) ([]FileContext, error) {
	out := make([]FileContext, 0, len(paths))
	for _, p := range paths {
		commits, err := d.baseCommits(ctx, t, base, p)
		if err != nil {
			return nil, err
		}
		out = append(out, FileContext{Path: p, Commits: commits})
	}
	owners, err := d.commitOwners(ctx, t.Worktree)
	if err != nil {
		// Attribution is best effort; the worker still needs the conflict list.
		return out, nil
	}
	for i := range out {
		for j := range out[i].Commits {
			out[i].Commits[j].Task = owners[out[i].Commits[j].SHA]
		}
	}
	return out, nil
}

func (d Deps) baseCommits(ctx context.Context, t registry.Task, base, path string) ([]CommitInfo, error) {
	out, err := d.Git.Run(ctx, t.Worktree, "--literal-pathspecs", "log", logFormat,
		t.BaseSHA+".."+base, "--", path)
	if err != nil {
		return nil, fmt.Errorf("list base commits for %s: %w", path, err)
	}
	var commits []CommitInfo
	for line := range strings.SplitSeq(out, "\n") {
		sha, subject, ok := strings.Cut(line, logFieldSep)
		if !ok {
			continue
		}
		commits = append(commits, CommitInfo{SHA: sha, Subject: subject})
	}
	return commits, nil
}

// commitOwners maps every commit named by a "landed" journal entry to the task that landed it.
func (d Deps) commitOwners(ctx context.Context, worktree string) (map[string]string, error) {
	entries, err := d.Reg.Entries()
	if err != nil {
		return nil, fmt.Errorf("read journal: %w", err)
	}
	owners := map[string]string{}
	for _, r := range landedRanges(entries) {
		out, err := d.Git.Run(ctx, worktree, "rev-list", r.before+".."+r.after)
		if gitx.ExitCode(err) == exitBadRevision {
			// A rewritten history leaves unreachable shas in old entries; those commits stay unattributed.
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list commits landed by %s: %w", r.task, err)
		}
		for sha := range strings.SplitSeq(out, "\n") {
			if sha != "" {
				owners[sha] = r.task
			}
		}
	}
	return owners, nil
}

func landedRanges(entries []registry.Entry) []landedRange {
	var out []landedRange
	for _, e := range entries {
		if e.Event != eventLanded {
			continue
		}
		before, after := e.Fields[fieldBaseBefore], e.Fields[fieldBaseAfter]
		if before == "" || after == "" {
			continue
		}
		out = append(out, landedRange{task: e.Task, before: before, after: after})
	}
	return out
}
