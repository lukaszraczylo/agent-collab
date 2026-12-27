package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/treelock"
)

const (
	dirMode   = 0o750
	collabDir = "collab"
	// legacyLandDir is the old landing root under collab/, kept for trees that a crashed old binary left.
	legacyLandDir = "land"

	worktreesDir = ".worktrees"
	bareTreesDir = "trees"
	landRootName = ".land"
	gitDirName   = ".git"
	infoDirName  = "info"
	excludeName  = "exclude"
	excludeEntry = "/" + worktreesDir + "/"
	excludeProbe = worktreesDir + "/" + landRootName + "/x"
	excludeMode  = 0o600
	exitNegative = 1 // git check-ignore: path is not ignored

	porcelainWorktree = "worktree "
	porcelainBranch   = "branch "
)

// stateDir returns <common dir>/collab/<sub>/<id>. It refuses an id that could leave <sub>.
func (l *lander) stateDir(sub, id string) (string, error) {
	if err := registry.ValidID(id); err != nil {
		return "", err
	}
	root := filepath.Join(l.commonDir, collabDir, sub)
	p := filepath.Join(root, id)
	if !within(root, p) {
		return "", fmt.Errorf("path %s is outside %s", p, root)
	}
	return p, nil
}

// LandRoot returns the directory that holds the throwaway landing and ratchet worktrees.
// It sits beside the task worktrees, outside the git dir, because tools refuse a path with a .git segment.
func LandRoot(commonDir string) string {
	if filepath.Base(commonDir) == gitDirName {
		return filepath.Join(filepath.Dir(commonDir), worktreesDir, landRootName)
	}
	return filepath.Join(commonDir, bareTreesDir, landRootName)
}

// LegacyLandRoot returns the old landing root under the git common dir.
func LegacyLandRoot(commonDir string) string {
	return filepath.Join(commonDir, collabDir, legacyLandDir)
}

// EnsureLandRoot creates the landing root and hides it from git status, as collab start hides .worktrees/.
func EnsureLandRoot(ctx context.Context, git gitx.Runner, commonDir string) (string, error) {
	root := LandRoot(commonDir)
	if err := os.MkdirAll(root, dirMode); err != nil {
		return "", fmt.Errorf("create %s: %w", root, err)
	}
	if filepath.Base(commonDir) != gitDirName {
		return root, nil
	}
	_, err := git.Run(ctx, filepath.Dir(commonDir), "check-ignore", "-q", "--", excludeProbe)
	switch {
	case err == nil:
		return root, nil
	case gitx.ExitCode(err) != exitNegative:
		return "", fmt.Errorf("check %s is ignored: %w", worktreesDir, err)
	}
	return root, appendExclude(filepath.Join(commonDir, infoDirName), excludeEntry)
}

func appendExclude(infoDir, entry string) error {
	if err := os.MkdirAll(infoDir, dirMode); err != nil {
		return fmt.Errorf("create %s: %w", infoDir, err)
	}
	path := filepath.Join(infoDir, excludeName)
	existing, err := os.ReadFile(path) // #nosec G304 -- fixed name under the git common dir
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		entry = "\n" + entry
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, excludeMode) // #nosec G304 -- fixed name under the git common dir
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	_, werr := f.WriteString(entry + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("write %s: %w", path, werr)
	}
	return nil
}

// within reports whether p is a strict descendant of root.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// addLandTree creates the throwaway detached worktree of the submitted tip. A non-empty path must be
// removed even when the error is set.
func (l *lander) addLandTree(ctx context.Context, t registry.Task) (string, error) {
	if err := registry.ValidID(t.ID); err != nil {
		return "", err
	}
	root, err := EnsureLandRoot(ctx, l.o.Git, l.commonDir)
	if err != nil {
		return "", err
	}
	wt := filepath.Join(root, t.ID)
	for _, stale := range []string{wt, filepath.Join(LegacyLandRoot(l.commonDir), t.ID)} {
		if err := l.removeLandTree(ctx, stale); err != nil {
			return "", fmt.Errorf("clear stale land worktree: %w", err)
		}
	}
	if err := l.hold(wt); err != nil {
		return "", err
	}
	if _, err := l.git(ctx, l.commonDir, "worktree", "add", "--detach", wt, t.SubmittedSHA); err != nil {
		return wt, fmt.Errorf("add land worktree: %w", err)
	}
	return wt, nil
}

// hold locks the tree at wt for this run, so collab doctor does not report it as a leftover.
func (l *lander) hold(wt string) error {
	release, err := treelock.Hold(wt)
	if err != nil {
		return fmt.Errorf("claim %s: %w", wt, err)
	}
	if l.holds == nil {
		l.holds = map[string]func() error{}
	}
	l.holds[wt] = release
	return nil
}

// removeLandTree clears the tree at wt and releases the hold that this run has on it.
func (l *lander) removeLandTree(ctx context.Context, wt string) error {
	err := l.clearLandTree(ctx, wt)
	var releaseErr error
	if release, ok := l.holds[wt]; ok {
		delete(l.holds, wt)
		releaseErr = release()
	}
	return errors.Join(err, wrap("release "+wt, releaseErr))
}

// clearLandTree deletes the worktree directory and its registration. A missing worktree is fine.
func (l *lander) clearLandTree(ctx context.Context, wt string) error {
	root, legacy := LandRoot(l.commonDir), LegacyLandRoot(l.commonDir)
	if !within(root, wt) && !within(legacy, wt) {
		return fmt.Errorf("refuse to remove %s: outside %s and %s", wt, root, legacy)
	}
	if pathExists(wt) {
		// The directory can be a leftover that git does not know; RemoveAll below covers it.
		_, _ = l.git(ctx, l.commonDir, "worktree", "remove", "--force", "--force", wt)
	}
	rmErr := os.RemoveAll(wt)
	_, pruneErr := l.git(ctx, l.commonDir, "worktree", "prune")
	return errors.Join(wrap("remove "+wt, rmErr), wrap("prune worktrees", pruneErr))
}

func wrap(msg string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", msg, err)
}

// baseWorktree returns the checkout that has the base branch, if any.
func (l *lander) baseWorktree(ctx context.Context) (string, bool, error) {
	out, err := l.git(ctx, l.commonDir, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false, fmt.Errorf("list worktrees: %w", err)
	}
	path := ""
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, porcelainWorktree):
			path = strings.TrimPrefix(line, porcelainWorktree)
		case line == porcelainBranch+l.baseRef() && pathExists(path):
			return path, true, nil
		}
	}
	return "", false, nil
}
