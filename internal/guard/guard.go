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
	"unicode"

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
	listedHex     = 12  // sha length in the list of commits an ambiguous waiver matches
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
	files, err := diffx.DiffRenames(ctx, g.git, in.Dir, in.BaseTip, in.Head)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	var findings []check.Finding
	for _, f := range files {
		if generated(in, f.Path) || (f.OldPath != "" && generated(in, f.OldPath)) {
			continue
		}
		hits, err := g.fileHits(ctx, in, window, f)
		if err != nil {
			return nil, err
		}
		findings = append(findings, hits...)
	}
	for i := range findings {
		applyWaiver(&findings[i], window, in.Task.Supersedes)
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
	var hits []check.Finding
	if f.Added || f.OldPath != "" {
		var err error
		if hits, err = g.resurrected(ctx, in, window, f.Path); err != nil {
			return nil, err
		}
	}
	if f.Added || (!f.Deleted && len(f.Hunks) == 0) {
		return hits, nil
	}
	var more []check.Finding
	var err error
	if f.Binary || f.Gitlink {
		more, err = g.opaque(ctx, in, window, f)
	} else {
		more, err = g.blameHits(ctx, in, window, f)
	}
	if err != nil {
		return nil, err
	}
	hits = append(hits, more...)
	if f.Deleted || f.Binary || f.Gitlink {
		return hits, nil
	}
	restored, err := g.restoredHits(ctx, in, window, f)
	if err != nil {
		return nil, err
	}
	for _, r := range restored {
		// A line changed back to its old text is already a line hit of the same commit.
		if !slices.ContainsFunc(more, func(h check.Finding) bool { return h.Commit == r.Commit }) {
			hits = append(hits, r)
		}
	}
	return hits, nil
}

// oldPath is the path the file has at the base tip.
func oldPath(f diffx.File) string { return cmp.Or(f.OldPath, f.Path) }

// opaque judges a file without lines to blame: it is a hit when a window commit touched the path.
func (g guard) opaque(ctx context.Context, in check.Input, window map[string]string, f diffx.File) ([]check.Finding, error) {
	path := oldPath(f)
	shas, err := g.pathLog(ctx, in, path)
	if err != nil {
		return nil, fmt.Errorf("%s: log %s: %w", Name, path, err)
	}
	kind := "binary file"
	if f.Gitlink {
		kind = "submodule"
	}
	var hits []check.Finding
	for _, sha := range shas {
		if _, ok := window[sha]; !ok {
			continue
		}
		hits = append(hits, check.Finding{
			Check:  Name,
			Path:   path,
			Commit: sha,
			Detail: fmt.Sprintf("changes or removes a %s that commit %s %q touched", kind, short(sha), window[sha]),
		})
	}
	return hits, nil
}

func (g guard) blameHits(ctx context.Context, in check.Input, window map[string]string, f diffx.File) ([]check.Finding, error) {
	path := oldPath(f)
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
		blamed, err := g.blame(ctx, in, path, chunk)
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
		detail := fmt.Sprintf("removes %d line(s) from commit %s %q", t.count, short(sha), window[sha])
		if f.OldPath != "" {
			detail += fmt.Sprintf(" (file renamed to %s)", f.Path)
		}
		hits = append(hits, check.Finding{Check: Name, Path: path, Line: t.first, Commit: sha, Detail: detail})
	}
	return hits, nil
}

type blamedLine struct {
	sha  string
	line int
}

func (g guard) blame(ctx context.Context, in check.Input, path string, ranges [][2]int) ([]blamedLine, error) {
	// An empty --ignore-revs-file resets the list that blame.ignoreRevsFile built from the worktree.
	args := []string{"blame", "--porcelain", "--ignore-revs-file", ""}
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

// pathLog lists the window commits that changed path, newest first. Merges are diffed against their first parent.
func (g guard) pathLog(ctx context.Context, in check.Input, path string, extra ...string) ([]string, error) {
	args := append([]string{"log", "--format=%H", "--no-renames", "--diff-merges=first-parent"}, extra...)
	out, err := g.git.Run(ctx, in.Dir, append(args, in.BaseSHA+".."+in.BaseTip, "--", ":(literal)"+path)...)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

// restoredHits reports lines that the task adds, that the task start held and that the base tip
// does not: work a window commit removed. A line without a letter or digit is too common to judge.
// Lean: Collab.Guard.restore_complete and restore_sound.
func (g guard) restoredHits(ctx context.Context, in check.Input, window map[string]string, f diffx.File) ([]check.Finding, error) {
	type added struct {
		text string
		line int
	}
	var candidates []added
	for _, h := range f.Hunks {
		for i, text := range h.Added {
			if judgeable(text) {
				candidates = append(candidates, added{text: text, line: h.NewStart + i})
			}
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	path := oldPath(f)
	shas, err := g.pathLog(ctx, in, path)
	if err != nil {
		return nil, fmt.Errorf("%s: log %s: %w", Name, path, err)
	}
	if len(shas) == 0 {
		return nil, nil
	}
	tip, ok, err := g.blobLines(ctx, in, in.BaseTip, path)
	if err != nil || !ok {
		return nil, err
	}
	start, ok, err := g.blobLines(ctx, in, in.BaseSHA, path)
	if err != nil || !ok {
		return nil, err
	}
	count, first := 0, 0
	for _, c := range candidates {
		if _, kept := tip[c.text]; kept {
			continue
		}
		if _, held := start[c.text]; !held {
			continue
		}
		if count == 0 {
			first = c.line
		}
		count++
	}
	if count == 0 {
		return nil, nil
	}
	sha := shas[0]
	return []check.Finding{{
		Check:  Name,
		Path:   path,
		Line:   first,
		Commit: sha,
		Detail: fmt.Sprintf("re-adds %d line(s) that the window removed, last changed by commit %s %q", count, short(sha), window[sha]),
	}}, nil
}

// judgeable reports a line that holds a letter or a digit.
func judgeable(text string) bool {
	return strings.IndexFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0
}

// blobLines returns the set of lines of path at rev; ok is false when rev has no such file.
func (g guard) blobLines(ctx context.Context, in check.Input, rev, path string) (map[string]struct{}, bool, error) {
	obj := rev + ":" + path
	listed, err := g.git.Run(ctx, in.Dir, "ls-tree", "--name-only", rev, "--", ":(literal)"+path)
	if err != nil {
		return nil, false, fmt.Errorf("%s: find %s: %w", Name, obj, err)
	}
	if listed == "" {
		return nil, false, nil
	}
	out, err := g.git.Run(ctx, in.Dir, "cat-file", "blob", obj)
	if err != nil {
		return nil, false, fmt.Errorf("%s: read %s: %w", Name, obj, err)
	}
	lines := map[string]struct{}{}
	for line := range strings.Lines(out) {
		lines[strings.TrimSuffix(line, "\n")] = struct{}{}
	}
	return lines, true, nil
}

// resurrected reports a path that the task adds and a window commit deleted.
func (g guard) resurrected(ctx context.Context, in check.Input, window map[string]string, path string) ([]check.Finding, error) {
	shas, err := g.pathLog(ctx, in, path, "--diff-filter=D")
	if err != nil {
		return nil, fmt.Errorf("%s: log deletions of %s: %w", Name, path, err)
	}
	if len(shas) == 0 {
		return nil, nil
	}
	sha := shas[0]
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

// applyWaiver waives f when a waiver names its path and a prefix that matches exactly one window commit.
func applyWaiver(f *check.Finding, window map[string]string, supersedes []registry.Supersede) {
	var ambiguous string
	for _, s := range supersedes {
		prefix := strings.ToLower(s.Commit)
		if s.Path != f.Path || len(prefix) < minWaiverHex || !strings.HasPrefix(f.Commit, prefix) {
			continue
		}
		matches := windowMatches(window, prefix)
		if len(matches) > 1 {
			ambiguous = fmt.Sprintf("waiver prefix %q is ambiguous, it matches %s", prefix, strings.Join(matches, ", "))
			continue
		}
		f.Waived = true
		f.Reason = s.Reason
		return
	}
	if ambiguous != "" {
		f.Detail += "; " + ambiguous
	}
}

// windowMatches returns the short shas of the window commits that start with prefix, sorted.
func windowMatches(window map[string]string, prefix string) []string {
	var matches []string
	for sha := range window {
		if strings.HasPrefix(sha, prefix) {
			matches = append(matches, sha[:min(len(sha), listedHex)])
		}
	}
	slices.Sort(matches)
	return matches
}

func short(sha string) string {
	return sha[:min(len(sha), minWaiverHex)]
}
