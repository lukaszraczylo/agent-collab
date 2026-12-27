package hook

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	gitEntry = ".git"
	// maxLinks matches the symlink limit of filepath.EvalSymlinks.
	maxLinks = 255
	// movedAway is why a session may not change a task that another session holds.
	movedAway = "moved to another session"
)

// CheckWrite decides whether the file at absolute path may be written.
// It starts no git process unless the nearest checkout opted in with .collab.yaml.
func CheckWrite(ctx context.Context, git gitx.Runner, open Opener, path string) (Decision, error) {
	return CheckWriteBy(ctx, git, open, path, "", "")
}

// CheckWriteBy is CheckWrite for a known session, which may not write in a worktree that moved away from it.
func CheckWriteBy(ctx context.Context, git gitx.Runner, open Opener, path, session, socket string) (Decision, error) {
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
	// Before the ignore rule: a removed worktree is an ignored path of the base checkout.
	id, why, releasedErr := releasedTask(open, repo, resolved, session, socket)
	if id != "" {
		return deny(fmt.Sprintf("write denied: task %q %s. Stop work on it and do not edit its worktree", id, why)), nil
	}
	d, err := checkPolicy(ctx, git, open, repo, resolved)
	if releasedErr != nil {
		d.Warnings = append(d.Warnings, releasedErr.Error())
	}
	return d, err
}

// releasedTask returns the id of the task whose worktree holds path and was taken from session
// or from a handoff receiver, and why. It reads only the record that the path names.
func releasedTask(open Opener, repo gitx.Repo, path, session, socket string) (id, why string, err error) {
	trees, err := task.TreesDir(repo)
	if err != nil {
		return "", "", nil //nolint:nilerr // collab creates no task in a layout that has no trees directory
	}
	if trees, err = resolvePath(trees); err != nil {
		return "", "", err
	}
	rel, ok := relativeTo(trees, path)
	id, _, _ = strings.Cut(rel, "/")
	if !ok || registry.ValidID(id) != nil {
		return "", "", nil
	}
	t, err := open(repo.CommonDir).Get(id)
	if errors.Is(err, registry.ErrNotFound) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	deps := task.Deps{CommonDir: repo.CommonDir}
	if t.State != registry.StateAbandoned {
		if !t.State.Live() || session == "" && socket == "" {
			return "", "", nil
		}
		moved, err := task.MovedFrom(deps, id, session, socket)
		if err != nil || !moved {
			return "", "", err
		}
		return id, movedAway, nil
	}
	released, err := task.Released(deps, t)
	if err != nil || !released {
		return "", "", err
	}
	return id, "was withdrawn from its session", nil
}

// checkPolicy judges the resolved path by the scope rules of the checkout.
func checkPolicy(ctx context.Context, git gitx.Runner, open Opener, repo gitx.Repo, resolved string) (Decision, error) {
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

// resolvePath makes path absolute-clean and follows every symlink, also a dangling one, because a
// write follows it. Existing names take the letter case on disk. The result compares equal to the paths git reports (macOS /var versus /private/var).
func resolvePath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("path %q is not absolute", path)
	}
	sep := string(filepath.Separator)
	cur := sep
	parts := strings.Split(filepath.Clean(path), sep)
	links := 0
	for len(parts) > 0 {
		name := parts[0]
		parts = parts[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, name)
		info, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			cur = next
			continue
		}
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", path, err)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			cur = filepath.Join(cur, storedName(cur, name, info))
			continue
		}
		if links++; links > maxLinks {
			return "", fmt.Errorf("resolve %s: %w", path, syscall.ELOOP)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", path, err)
		}
		if filepath.IsAbs(target) {
			cur = sep
		}
		parts = append(strings.Split(target, sep), parts...)
	}
	return cur, nil
}

// storedName returns the name under which dir holds the entry that name reaches. A case-insensitive
// file system reaches one entry by any letter case. It returns name when dir cannot be listed.
func storedName(dir, name string, info fs.FileInfo) string {
	f, err := os.Open(dir) // #nosec G304 -- lists names only
	if err != nil {
		return name
	}
	defer func() { _ = f.Close() }()
	entries, err := f.Readdirnames(-1)
	if err != nil || slices.Contains(entries, name) {
		return name
	}
	for _, entry := range entries {
		if !strings.EqualFold(entry, name) {
			continue
		}
		if other, err := os.Lstat(filepath.Join(dir, entry)); err == nil && os.SameFile(info, other) {
			return entry
		}
	}
	return name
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
