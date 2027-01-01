package queue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/diffx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// LandingKey is the git config key that marks the commits of a rebase that land or verify runs.
const LandingKey = "collab.landing"

// maxRebaseStops bounds the conflict stops one rebase can resolve.
const maxRebaseStops = 1000

// noRebaseMessage is matched in lower case, because git versions differ in the first letter.
const noRebaseMessage = "no rebase in progress"

// mergeLostFormat names no `collab sync`, because a sync drops the same content.
const mergeLostFormat = "a merge commit holds changes that land would drop: %s; " +
	"replace the branch commits with plain ones (git reset --soft $(git merge-base HEAD %s), then git commit) and submit again"

// stop is the state of a rebase after one step: a verdict that ends the task, or the error of
// the next step (nil when the rebase finished).
type stop struct {
	verdict *verdict
	next    error
}

func (l *lander) rebaseCmd(ctx context.Context, wt string, args ...string) (string, error) {
	// rerere must not decide a merge on its own; updateRefs would move branches the task does not
	// own; rebaseMerges would land merge commits. LandingKey reaches the hooks of the rebase.
	full := append([]string{
		"-c", "rerere.enabled=false", "-c", "rebase.updateRefs=false", "-c", "rebase.rebaseMerges=false",
		"-c", LandingKey + "=true",
	}, args...)
	return l.git(ctx, wt, full...)
}

// rebase replays the task onto baseTip. A verdict reports a conflict or a failed regeneration;
// an error means the rebase failed for a reason that is not a conflict.
func (l *lander) rebase(ctx context.Context, wt string, cfg *config.Config, baseTip string) (*verdict, error) {
	_, err := l.rebaseCmd(ctx, wt, "rebase", "--no-autostash", baseTip)
	for stops := 0; err != nil; stops++ {
		s, rerr := l.resolveStop(ctx, wt, cfg, baseTip, err, stops)
		if rerr != nil || s.verdict != nil {
			return s.verdict, errors.Join(rerr, l.abortRebase(ctx, wt))
		}
		err = s.next
	}
	return nil, nil
}

// checkMerges rejects a task whose merge commits hold content that the linear rebase did not
// keep. It compares the rebased tree with a merge of the submitted tip into baseTip; generated
// paths are rebuilt, so they do not count.
func (l *lander) checkMerges(ctx context.Context, wt string, cfg *config.Config, baseTip, submitted string) (*verdict, error) {
	merges, err := l.git(ctx, wt, "rev-list", "--min-parents=2", baseTip+".."+submitted)
	if err != nil {
		return nil, fmt.Errorf("list merge commits: %w", err)
	}
	if merges == "" {
		return nil, nil
	}
	// Exit 1 means the merge conflicts; the tree it prints then differs in the conflicted files.
	out, err := l.git(ctx, wt, "merge-tree", "--write-tree", "--no-messages", baseTip, submitted)
	if err != nil && gitx.ExitCode(err) != exitNegative {
		return nil, fmt.Errorf("merge %s into %s: %w", submitted, baseTip, err)
	}
	merged, _, _ := strings.Cut(out, "\n")
	names, err := diffx.Names(ctx, l.o.Git, wt, merged, headRef)
	if err != nil {
		return nil, err
	}
	var lost []string
	for _, p := range names {
		if _, generated := coveringEntries(cfg, []string{p}); !generated {
			lost = append(lost, p)
		}
	}
	if len(lost) == 0 {
		return nil, nil
	}
	return rejectedBy(capHead(fmt.Sprintf(mergeLostFormat, strings.Join(lost, pathSep), l.base), MaxDetailBytes)), nil
}

// resolveStop handles one failed rebase step.
func (l *lander) resolveStop(ctx context.Context, wt string, cfg *config.Config, baseTip string, cause error, stops int) (stop, error) {
	if ctx.Err() != nil || stops >= maxRebaseStops {
		return stop{}, fmt.Errorf("rebase stopped: %w", errors.Join(cause, ctx.Err()))
	}
	files, err := l.unmerged(ctx, wt)
	if err != nil {
		return stop{}, err
	}
	if len(files) == 0 {
		return stop{}, fmt.Errorf("rebase failed without a conflict: %w", cause)
	}
	entries, ok := coveringEntries(cfg, files)
	if !ok {
		return stop{verdict: conflictVerdict(files)}, nil
	}
	v, err := l.resolveGenerated(ctx, wt, baseTip, files, entries, cfg.GateTimeout)
	if err != nil || v != nil {
		return stop{verdict: v}, err
	}
	return stop{next: l.continueRebase(ctx, wt)}, nil
}

// abortRebase ends a stopped rebase; it accepts that none is running.
func (l *lander) abortRebase(ctx context.Context, wt string) error {
	_, err := l.rebaseCmd(context.WithoutCancel(ctx), wt, "rebase", "--abort")
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), noRebaseMessage) {
		return fmt.Errorf("abort rebase: %w", err)
	}
	return nil
}

func (l *lander) unmerged(ctx context.Context, wt string) ([]string, error) {
	out, err := l.git(ctx, wt, "diff", "--name-only", "--diff-filter=U", "-z")
	if err != nil {
		return nil, fmt.Errorf("list unmerged paths: %w", err)
	}
	return splitNUL(out), nil
}

func conflictVerdict(files []string) *verdict {
	list := capHead(strings.Join(files, ", "), MaxDetailBytes)
	return &verdict{
		state: registry.StateConflict, event: EventConflict,
		detail: "rebase conflict in " + list,
		fields: map[string]string{FieldFiles: list},
	}
}

// coveringEntries returns the generated entries that cover every file, or false.
func coveringEntries(cfg *config.Config, files []string) ([]config.Generated, bool) {
	var entries []config.Generated
	seen := map[int]bool{}
	for _, f := range files {
		idx := -1
		for i, g := range cfg.Generated {
			if covers(g.Path, f) {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil, false
		}
		if !seen[idx] {
			seen[idx] = true
			entries = append(entries, cfg.Generated[idx])
		}
	}
	return entries, true
}

func covers(generated, file string) bool {
	g := strings.TrimSuffix(generated, "/")
	return file == g || strings.HasPrefix(file, g+"/")
}

// resolveGenerated takes the base version of each file, regenerates, and stages the result.
func (l *lander) resolveGenerated(ctx context.Context, wt, baseTip string, files []string,
	entries []config.Generated, limit time.Duration,
) (*verdict, error) {
	for _, f := range files {
		if err := l.restoreBase(ctx, wt, baseTip, f); err != nil {
			return nil, err
		}
	}
	for _, g := range entries {
		if v, err := l.runRegenerate(ctx, wt, g, limit); err != nil || v != nil {
			return v, err
		}
	}
	for _, f := range files {
		if _, err := l.gitLit(ctx, wt, "add", "-A", "--", f); err != nil {
			return nil, fmt.Errorf("stage %s: %w", f, err)
		}
	}
	return nil, nil
}

func (l *lander) restoreBase(ctx context.Context, wt, baseTip, path string) error {
	listed, err := l.gitLit(ctx, wt, "ls-tree", "--name-only", baseTip, "--", path)
	if err != nil {
		return fmt.Errorf("look up %s at %s: %w", path, baseTip, err)
	}
	args := []string{"checkout", baseTip, "--", path}
	if listed == "" {
		args = []string{"rm", "-f", "--quiet", "--", path}
	}
	if _, err := l.gitLit(ctx, wt, args...); err != nil {
		return fmt.Errorf("restore %s from base: %w", path, err)
	}
	return nil
}

// continueRebase resumes the rebase. It skips a commit whose resolution left nothing to commit.
func (l *lander) continueRebase(ctx context.Context, wt string) error {
	step := "--continue"
	if _, err := l.git(ctx, wt, "diff", "--cached", "--quiet"); err == nil {
		step = "--skip"
	} else if gitx.ExitCode(err) != exitNotFound {
		return fmt.Errorf("inspect index: %w", err)
	}
	_, err := l.rebaseCmd(ctx, wt, "-c", "core.editor=true", "rebase", step)
	return err
}

// runRegenerate runs one regenerate command under the gate timeout. A non-zero exit, a timeout
// and a signal become a rejection.
func (l *lander) runRegenerate(ctx context.Context, wt string, g config.Generated, limit time.Duration) (*verdict, error) {
	label := "regenerate " + g.Path + ": " + g.Regenerate
	began := time.Now()
	res, timedOut, err := runGate(ctx, l.o.Sh, wt, g.Regenerate, limit, io.Discard)
	// A signal with a live context is the command's own end; as a run error it would block the queue.
	if signalled(err) && ctx.Err() == nil {
		return rejectedByCommand(label, label+" killed by a signal", res, time.Since(began)), nil
	}
	if err != nil {
		return nil, fmt.Errorf("regenerate %s: %w", g.Path, err)
	}
	if timedOut {
		return timedOutVerdict("regenerate "+g.Path, g.Regenerate, label, limit, res, time.Since(began)), nil
	}
	if res.Code != 0 {
		return rejectedByCommand(label, label+" failed", res, time.Since(began)), nil
	}
	return nil, nil
}

// rejectedByCommand rejects a task whose command exited non-zero. what names the failure in the one-line reason.
func rejectedByCommand(label, what string, res cmdx.Result, elapsed time.Duration) *verdict {
	tail := capTail(res.Output, MaxDetailBytes)
	return &verdict{
		state: registry.StateRejected, event: EventRejected,
		detail: fmt.Sprintf("%s (exit %d)\n%s", label, res.Code, tail),
		fields: map[string]string{
			FieldGate: label, FieldDetail: tail, FieldReasonClass: ClassTest,
			FieldReason: oneLine(what) + ", " + wholeSeconds(elapsed),
		},
	}
}
