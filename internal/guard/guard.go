// Package guard rejects a task that removes work other tasks landed after it started.
package guard

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/diffx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

// Name is the Check.Name of the revert guard.
const Name = "revert-guard"

const (
	blameChunk    = 200 // -L ranges per git blame call, to stay below the argument limit
	minWaiverHex  = 7   // shortest commit prefix a waiver can use
	logFieldCount = 2
	logSeparator  = "\t"
)

var blameHeader = regexp.MustCompile(`^([0-9a-f]{40,64}) \d+ (\d+)`)

type guard struct {
	git gitx.Runner
}

// New returns the revert guard, which reads history through git.
func New(git gitx.Runner) check.Check {
	return guard{git: git}
}

// Name implements check.Check.
func (guard) Name() string { return Name }

// Run implements check.Check.
func (g guard) Run(ctx context.Context, in check.Input) ([]check.Finding, error) {
	if in.BaseSHA == in.BaseTip {
		return nil, nil
	}
	window, err := g.window(ctx, in)
	if err != nil {
		return nil, err
	}
	if len(window) == 0 {
		return nil, nil
	}
	files, err := diffx.Diff(ctx, g.git, in.Dir, in.BaseTip, in.Head)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	var findings []check.Finding
	for _, f := range files {
		if f.Binary || generated(in, f.Path) {
			continue
		}
		hits, err := g.fileHits(ctx, in, window, f)
		if err != nil {
			return nil, err
		}
		findings = append(findings, hits...)
	}
	for i := range findings {
		applyWaiver(&findings[i], in.Task.Supersedes)
	}
	slices.SortFunc(findings, compareFindings)
	return findings, nil
}

func generated(in check.Input, path string) bool {
	if in.Config == nil {
		return false
	}
	for _, g := range in.Config.GeneratedPaths() {
		if scope.Covers(g, path) {
			return true
		}
	}
	return false
}

func compareFindings(a, b check.Finding) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Commit, b.Commit))
}

// window maps each commit in BaseSHA..BaseTip to its subject.
func (g guard) window(ctx context.Context, in check.Input) (map[string]string, error) {
	out, err := g.git.Run(ctx, in.Dir, "log", "--format=%H%x09%s", in.BaseSHA+".."+in.BaseTip)
	if err != nil {
		return nil, fmt.Errorf("%s: list window: %w", Name, err)
	}
	window := map[string]string{}
	for line := range strings.Lines(out) {
		sha, subject, ok := strings.Cut(strings.TrimRight(line, "\n"), logSeparator)
		if !ok {
			return nil, fmt.Errorf("%s: unexpected log line %q", Name, line)
		}
		window[sha] = subject
	}
	return window, nil
}

func (g guard) fileHits(ctx context.Context, in check.Input, window map[string]string, f diffx.File) ([]check.Finding, error) {
	if f.Added {
		return g.resurrected(ctx, in, window, f.Path)
	}
	var ranges [][2]int
	for _, h := range f.Hunks {
		if h.OldCount > 0 {
			ranges = append(ranges, [2]int{h.OldStart, h.OldStart + h.OldCount - 1})
		}
	}
	if len(ranges) == 0 {
		return nil, nil
	}
	type tally struct{ first, count int }
	byCommit := map[string]*tally{}
	for chunk := range slices.Chunk(ranges, blameChunk) {
		blamed, err := g.blame(ctx, in, f.Path, chunk)
		if err != nil {
			return nil, err
		}
		for _, b := range blamed {
			if _, ok := window[b.sha]; !ok {
				continue
			}
			t := byCommit[b.sha]
			if t == nil {
				t = &tally{first: b.line}
				byCommit[b.sha] = t
			}
			t.first = min(t.first, b.line)
			t.count++
		}
	}
	var hits []check.Finding
	for sha, t := range byCommit {
		hits = append(hits, check.Finding{
			Check:  Name,
			Path:   f.Path,
			Line:   t.first,
			Commit: sha,
			Detail: fmt.Sprintf("removes %d line(s) from commit %s %q", t.count, short(sha), window[sha]),
		})
	}
	return hits, nil
}

type blamedLine struct {
	sha  string
	line int
}

func (g guard) blame(ctx context.Context, in check.Input, path string, ranges [][2]int) ([]blamedLine, error) {
	args := []string{"blame", "--porcelain"}
	for _, r := range ranges {
		args = append(args, "-L", fmt.Sprintf("%d,%d", r[0], r[1]))
	}
	args = append(args, in.BaseTip, "--", path)
	out, err := g.git.Run(ctx, in.Dir, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: blame %s: %w", Name, path, err)
	}
	var lines []blamedLine
	for line := range strings.Lines(out) {
		m := blameHeader.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		n, err := strconv.Atoi(m[2])
		if err != nil {
			return nil, fmt.Errorf("%s: blame %s: line number %q: %w", Name, path, m[2], err)
		}
		lines = append(lines, blamedLine{sha: m[1], line: n})
	}
	return lines, nil
}

// resurrected reports a path that the task adds and a window commit deleted.
func (g guard) resurrected(ctx context.Context, in check.Input, window map[string]string, path string) ([]check.Finding, error) {
	out, err := g.git.Run(ctx, in.Dir, "log", "--diff-filter=D", "--format=%H", "--no-renames",
		in.BaseSHA+".."+in.BaseTip, "--", ":(literal)"+path)
	if err != nil {
		return nil, fmt.Errorf("%s: log deletions of %s: %w", Name, path, err)
	}
	sha, _, _ := strings.Cut(out, "\n")
	if _, ok := window[sha]; !ok {
		return nil, nil
	}
	return []check.Finding{{
		Check:  Name,
		Path:   path,
		Commit: sha,
		Detail: fmt.Sprintf("re-adds a file deleted by commit %s %q", short(sha), window[sha]),
	}}, nil
}

func applyWaiver(f *check.Finding, supersedes []registry.Supersede) {
	for _, s := range supersedes {
		if s.Path == f.Path && len(s.Commit) >= minWaiverHex && strings.HasPrefix(f.Commit, strings.ToLower(s.Commit)) {
			f.Waived = true
			f.Reason = s.Reason
			return
		}
	}
}

func short(sha string) string {
	return sha[:min(len(sha), minWaiverHex)]
}
