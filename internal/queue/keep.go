package queue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

const (
	keptDir       = "kept"
	ignoredMarker = "!! "
	dirSuffix     = "/"
	dirPerm       = 0o750
)

// keepIgnored moves the ignored files that a keep prefix covers out of the task worktree, so
// that removing the worktree does not delete them. It returns the directory that holds them,
// which is empty when nothing moved. The directory is set even when a later move fails.
func (l *lander) keepIgnored(ctx context.Context, t registry.Task, keep []string) (string, error) {
	if len(keep) == 0 {
		return "", nil
	}
	moves, err := l.keepPaths(ctx, t.Worktree, keep)
	if err != nil {
		return "", fmt.Errorf("list ignored files: %w", err)
	}
	if len(moves) == 0 {
		return "", nil
	}
	dest, err := l.stateDir(keptDir, t.ID)
	if err != nil {
		return "", err
	}
	moved := false
	for _, rel := range moves {
		if err := moveTree(filepath.Join(t.Worktree, rel), filepath.Join(dest, rel)); err != nil {
			err = fmt.Errorf("keep ignored %s: %w", rel, err)
			if moved {
				return dest, err
			}
			return "", err
		}
		moved = true
	}
	return dest, nil
}

// keepPaths lists the ignored paths of wt that a keep prefix covers.
func (l *lander) keepPaths(ctx context.Context, wt string, keep []string) ([]string, error) {
	ignored, err := l.ignoredPaths(ctx, wt)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range ignored {
		rel := strings.TrimSuffix(p, dirSuffix)
		switch {
		case covered(keep, rel):
			out = append(out, rel)
		case rel != p && hasKeepUnder(keep, rel):
			// An ignored directory is listed whole; a keep prefix below it needs the files.
			files, err := l.ignoredPaths(ctx, wt, rel)
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if covered(keep, f) {
					out = append(out, f)
				}
			}
		}
	}
	return out, nil
}

// ignoredPaths lists ignored paths under wt, or under the given pathspec with every file named.
func (l *lander) ignoredPaths(ctx context.Context, wt string, within ...string) ([]string, error) {
	args := []string{"status", "--porcelain", "--ignored", "-z"}
	if len(within) > 0 {
		args = append(args, "--untracked-files=all", "--")
		args = append(args, within...)
	}
	out, err := l.gitLit(ctx, wt, args...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range splitNUL(out) {
		if p, ok := strings.CutPrefix(entry, ignoredMarker); ok {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

func covered(keep []string, rel string) bool {
	for _, k := range keep {
		if scope.Covers(k, rel) {
			return true
		}
	}
	return false
}

func hasKeepUnder(keep []string, dir string) bool {
	for _, k := range keep {
		if scope.Covers(dir, k) {
			return true
		}
	}
	return false
}

// moveTree renames src to dst, and copies then removes it when they are on different devices.
func moveTree(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), dirPerm); err != nil {
		return err
	}
	err := os.Rename(src, dst)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	if err := copyTree(src, dst); err != nil {
		return errors.Join(err, os.RemoveAll(dst))
	}
	return os.RemoveAll(src)
}

// copyTree copies a file, symlink or directory tree, keeping file modes.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target) // #nosec G122 -- destination is under the collab state dir; the tree is idle after landing
		case info.Mode().IsRegular():
			return copyFile(p, target, info.Mode().Perm())
		}
		return fmt.Errorf("%s is not a regular file, directory or symlink", p)
	})
}

func copyFile(src, dst string, perm fs.FileMode) (err error) {
	in, err := os.Open(src) // #nosec G304 -- path comes from git's listing of the task worktree
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm) // #nosec G304 -- under the collab state dir
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	_, err = io.Copy(out, in)
	return err
}
