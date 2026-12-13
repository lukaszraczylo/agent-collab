package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/audit"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	hookPath      = "hooks/pre-commit"
	hookMarker    = "collab check-commit"
	execBits      = 0o111
	mergeSuffix   = " (merge commit)"
	shortSHALen   = 8
	exitNotAnc    = 1
	absolutePath  = "--path-format=absolute"
	revParseVerb  = "rev-parse"
	registryLabel = "task registry"
)

func (i *inspector) checkGitVersion(ctx context.Context) error {
	v, err := gitx.InstalledVersion(ctx, i.git, i.repo.CommonDir)
	if err != nil {
		return err
	}
	if !v.Supported() {
		i.add(KindGitVersion, "git", fmt.Sprintf("installed git %s is older than the minimum %s", v, gitx.MinVersion()))
	}
	return nil
}

func (i *inspector) checkUnreadable(bad []registry.Unreadable) {
	for _, u := range bad {
		detail := u.Err.Error()
		if !strings.Contains(detail, u.Path) {
			detail += " (" + u.Path + ")"
		}
		i.add(KindTaskUnreadable, u.Path, detail)
	}
}

func (i *inspector) addRegistryMissing(trees int) {
	root := filepath.Join(i.repo.CommonDir, collabDir)
	i.add(KindRegistryMissing, root, fmt.Sprintf("no task records in the %s, but %d agent branch(es) and %d agent worktree(s) exist",
		registryLabel, len(i.branches), trees))
}

func (i *inspector) baseBranch(tasks []registry.Task) string {
	if base := registry.PinnedBase(tasks); base != "" {
		return base
	}
	return i.base
}

func (i *inspector) checkJournal(ctx context.Context, tasks []registry.Task) error {
	entries, err := i.reg.Entries()
	if err != nil {
		return fmt.Errorf("read journal: %w", err)
	}
	if err := i.checkInterrupted(ctx, tasks, entries); err != nil {
		return err
	}
	commits, err := audit.Unjournalled(ctx, i.git, i.repo.CommonDir, tasks, entries)
	if err != nil {
		return fmt.Errorf("audit base commits: %w", err)
	}
	for _, c := range commits {
		detail := fmt.Sprintf("%q reached the base branch outside collab land", c.Subject)
		if c.Merge {
			detail += mergeSuffix
		}
		i.add(KindUnjournalled, c.SHA, detail)
	}
	if err := i.checkHook(ctx, tasks); err != nil {
		return err
	}
	return i.checkConfig(ctx, tasks)
}

// checkConfig reports the warnings of the config on the base branch, the one every command reads.
func (i *inspector) checkConfig(ctx context.Context, tasks []registry.Task) error {
	base := i.baseBranch(tasks)
	if base == "" || !OptedIn(ctx, i.git, i.repo.CommonDir, base) {
		return nil
	}
	cfg, err := config.LoadRef(ctx, i.git, i.repo.CommonDir, headsPrefix+base)
	var perr *config.ParseError
	if errors.As(err, &perr) {
		i.add(KindConfigWarning, config.FileName, "invalid config on "+base+": "+perr.Error())
		return nil
	}
	if err != nil {
		return fmt.Errorf("load config from %s: %w", base, err)
	}
	for _, w := range cfg.Warnings {
		i.add(KindConfigWarning, config.FileName, w)
	}
	return nil
}

// checkInterrupted reports queued tasks whose landing fast-forwarded the base but never journalled landed.
func (i *inspector) checkInterrupted(ctx context.Context, tasks []registry.Task, entries []registry.Entry) error {
	for _, t := range registry.Queued(tasks) {
		head, ok := interruptedHead(t, entries)
		if !ok || t.Base == "" || !audit.ValidSHA(head) || !i.baseExists(ctx, t.Base) {
			continue
		}
		_, err := i.git.Run(ctx, i.repo.CommonDir, "merge-base", "--is-ancestor", head, headsPrefix+t.Base)
		if gitx.ExitCode(err) == exitNotAnc {
			continue
		}
		if err != nil {
			return fmt.Errorf("check landing of %s: %w", t.ID, err)
		}
		i.add(KindLandingInterrupted, t.ID, fmt.Sprintf("landing of %s stopped after the fast-forward to %s; the task is still queued",
			short(t.SubmittedSHA), short(head)))
	}
	return nil
}

// interruptedHead returns the head of the last landing intent for t's submitted commit when no landed entry follows it.
func interruptedHead(t registry.Task, entries []registry.Entry) (string, bool) {
	head, found := "", false
	for _, e := range entries {
		if e.Task != t.ID {
			continue
		}
		switch {
		case e.Event == queue.EventLandingIntent && e.Fields[queue.FieldSubmitted] == t.SubmittedSHA:
			head, found = e.Fields[queue.FieldHead], true
		case e.Event == queue.EventLanded:
			found = false
		}
	}
	return head, found
}

// OptedIn reports whether the base branch holds a .collab.yaml.
func OptedIn(ctx context.Context, git gitx.Runner, dir, base string) bool {
	if base == "" {
		return false
	}
	_, err := git.Run(ctx, dir, "cat-file", "-e", headsPrefix+base+":"+config.FileName)
	return err == nil
}

func (i *inspector) checkHook(ctx context.Context, tasks []registry.Task) error {
	if !OptedIn(ctx, i.git, i.repo.CommonDir, i.baseBranch(tasks)) {
		return nil
	}
	dir := i.repo.Top
	if dir == "" {
		dir = i.repo.CommonDir
	}
	path, err := i.git.Run(ctx, dir, revParseVerb, absolutePath, "--git-path", hookPath)
	if err != nil {
		return fmt.Errorf("locate pre-commit hook: %w", err)
	}
	if problem, err := hookProblem(path); err != nil {
		return err
	} else if problem != "" {
		i.add(KindHookInactive, path, problem)
	}
	return nil
}

func hookProblem(path string) (string, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "pre-commit hook file does not exist", nil
	}
	if err != nil {
		return "", fmt.Errorf("stat hook %s: %w", path, err)
	}
	if info.Mode().Perm()&execBits == 0 {
		return "pre-commit hook file is not executable", nil
	}
	data, err := os.ReadFile(path) // #nosec G304 -- path comes from git rev-parse --git-path
	if err != nil {
		return "", fmt.Errorf("read hook %s: %w", path, err)
	}
	if !strings.Contains(string(data), hookMarker) {
		return "pre-commit hook file does not contain `" + hookMarker + "`", nil
	}
	return "", nil
}

func short(sha string) string {
	if len(sha) > shortSHALen {
		return sha[:shortSHALen]
	}
	return sha
}
