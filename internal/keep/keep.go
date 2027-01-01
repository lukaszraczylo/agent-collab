// Package keep finds the ignored files of a task worktree and moves those that a keep prefix
// covers out of it, so that removing the worktree does not delete them.
package keep

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/scope"
)

const (
	ignoredMarker = "!! "
	dirSuffix     = "/"
	dirPerm       = 0o750
	attemptSep    = "."
)

// Split lists the ignored paths of wt: those that a prefix covers, and those that it does not.
// An ignored directory stays whole unless a prefix lies below it.
func Split(ctx context.Context, git gitx.Runner, wt string, prefixes []string) (kept, lost []string, err error) {
	ignored, err := ignoredPaths(ctx, git, wt)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range ignored {
		rel := strings.TrimSuffix(p, dirSuffix)
		switch {
		case covered(prefixes, rel):
			kept = append(kept, rel)
		case rel != p && hasPrefixUnder(prefixes, rel):
			files, err := ignoredPaths(ctx, git, wt, rel)
			if err != nil {
				return nil, nil, err
			}
			for _, f := range files {
				if covered(prefixes, f) {
					kept = append(kept, f)
				} else {
					lost = append(lost, f)
				}
			}
		default:
			lost = append(lost, p)
		}
	}
	return kept, lost, nil
}

// ignoredPaths lists ignored paths under wt, or under the given pathspec with every file named.
func ignoredPaths(ctx context.Context, git gitx.Runner, wt string, within ...string) ([]string, error) {
	args := []string{"--literal-pathspecs", "status", "--porcelain", "--ignored", "-z"}
	if len(within) > 0 {
		args = append(args, "--untracked-files=all", "--")
		args = append(args, within...)
	}
	out, err := git.Run(ctx, wt, args...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for entry := range strings.SplitSeq(out, "\x00") {
		if p, ok := strings.CutPrefix(entry, ignoredMarker); ok {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

func covered(prefixes []string, rel string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return scope.Covers(p, rel) })
}

func hasPrefixUnder(prefixes []string, dir string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return scope.Covers(dir, p) })
}

// Move moves the paths of wt into a new directory under root, named id, or id.2 and up when an
// earlier task of that id has one. It returns that directory, or "" when it holds nothing. The
// directory is set even when a later move fails.
func Move(root, id, wt string, paths []string) (string, error) {
	if len(paths) == 0 {
		return "", nil
	}
	dest, err := claim(root, id)
	if err != nil {
		return "", fmt.Errorf("keep ignored %s: %w", paths[0], err)
	}
	for _, rel := range paths {
		target := filepath.Join(dest, rel)
		if err := MoveTree(filepath.Join(wt, rel), target); err != nil {
			err = fmt.Errorf("keep ignored %s: %w", rel, err)
			if pruneEmpty(filepath.Dir(target), root) {
				return "", err
			}
			return dest, err
		}
	}
	return dest, nil
}

// claim creates the first free directory of id, so that no earlier kept files are overwritten.
func claim(root, id string) (string, error) {
	if err := registry.ValidID(id); err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, dirPerm); err != nil {
		return "", err
	}
	name := id
	for n := 2; ; n++ {
		dir := filepath.Join(root, name)
		err := os.Mkdir(dir, dirPerm)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		name = id + attemptSep + strconv.Itoa(n)
	}
}

// pruneEmpty removes dir and its parents up to root while they are empty. It reports whether
// all of them are gone.
func pruneEmpty(dir, root string) bool {
	for ; dir != filepath.Clean(root); dir = filepath.Dir(dir) {
		if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	return true
}
