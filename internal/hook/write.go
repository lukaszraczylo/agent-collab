package hook

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

const gitEntry = ".git"

// CheckWrite decides whether the file at absolute path may be written.
// It starts no git process unless the nearest checkout opted in with .collab.yaml.
func CheckWrite(ctx context.Context, git gitx.Runner, open Opener, path string) (Decision, error) {
	resolved, err := resolvePath(path)
	if err != nil {
		return Decision{}, err
	}
	candidate, found := findCheckout(resolved)
	if !found || !fileExists(filepath.Join(candidate, config.FileName)) {
		return allow(), nil
	}
	repo, err := gitx.Discover(ctx, git, candidate)
	if err != nil {
		return Decision{}, fmt.Errorf("discover %s: %w", candidate, err)
	}
	rel, ok := relativeTo(repo.Top, resolved)
	if repo.Top == "" || !ok || isGitPath(rel) || within(repo.CommonDir, resolved) {
		return allow(), nil
	}
	ignored, err := isIgnored(ctx, git, repo.Top, rel)
	if err != nil {
		return Decision{}, err
	}
	if ignored {
		return allow(), nil
	}
	p, enabled, err := loadPolicy(ctx, git, open, repo)
	if be, ok := asBroken(err); ok {
		return be.decide("write to "+rel, rel), nil
	}
	if err != nil {
		return Decision{}, err
	}
	if !enabled {
		return allow(), nil
	}
	if reason := p.verdict(rel); reason != "" {
		return deny(fmt.Sprintf("write to %s denied: %s", rel, reason)).withWarnings(p), nil
	}
	return allow().withWarnings(p), nil
}

// resolvePath makes path absolute-clean and resolves symlinks of its nearest existing ancestor,
// so it compares equal to the paths git reports (macOS /var versus /private/var).
func resolvePath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("path %q is not absolute", path)
	}
	cur := filepath.Clean(path)
	rest := ""
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(resolved, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return "", fmt.Errorf("resolve %s: %w", cur, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("resolve %s: %w", path, err)
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// optedIn reports whether the checkout that holds dir has a .collab.yaml. It starts no process.
func optedIn(dir string) bool {
	resolved, err := resolvePath(dir)
	if err != nil {
		return true // cannot tell without git; let the full check decide
	}
	candidate, found := findCheckout(resolved)
	return found && fileExists(filepath.Join(candidate, config.FileName))
}

// findCheckout walks up from the directory of resolved to the first directory holding .git.
func findCheckout(resolved string) (string, bool) {
	dir := resolved
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		dir = filepath.Dir(dir)
	}
	for {
		if fileExists(filepath.Join(dir, gitEntry)) {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// isGitPath reports a path that is git's own, such as the .git file at a worktree top.
func isGitPath(rel string) bool {
	return rel == gitEntry || strings.HasPrefix(rel, gitEntry+"/")
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// relativeTo returns p relative to base with forward slashes; ok is false when p is outside base.
func relativeTo(base, p string) (string, bool) {
	rel, err := filepath.Rel(base, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func within(dir, p string) bool {
	_, ok := relativeTo(dir, p)
	return ok
}
