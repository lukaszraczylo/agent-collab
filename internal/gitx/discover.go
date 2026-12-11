package gitx

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const notRepoMessage = "not a git repository"

// Repo describes where a directory sits in a git clone.
type Repo struct {
	// Top is the worktree top level, empty inside a bare repository.
	Top string
	// CommonDir is the absolute git common dir shared by all worktrees.
	CommonDir string
	// Branch is the short branch name, empty when HEAD is detached.
	Branch string
	// Bare reports that the common dir is a bare repository.
	Bare bool
}

// Discover resolves the repository layout around dir.
func Discover(ctx context.Context, r Runner, dir string) (Repo, error) {
	common, err := r.Run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return Repo{}, notRepoOr(err, dir)
	}
	common, err = resolve(common)
	if err != nil {
		return Repo{}, err
	}
	repo := Repo{CommonDir: common}

	bare, err := r.Run(ctx, common, "rev-parse", "--is-bare-repository")
	if err != nil {
		return Repo{}, fmt.Errorf("discover bare state of %s: %w", common, err)
	}
	repo.Bare = bare == "true"

	inside, err := r.Run(ctx, dir, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		return Repo{}, fmt.Errorf("discover work tree of %s: %w", dir, err)
	}
	if inside == "true" {
		top, err := r.Run(ctx, dir, "rev-parse", "--show-toplevel")
		if err != nil {
			return Repo{}, fmt.Errorf("discover top level of %s: %w", dir, err)
		}
		if repo.Top, err = resolve(top); err != nil {
			return Repo{}, err
		}
	}

	// Exit 1 means detached HEAD; any other failure is a real error.
	branch, err := r.Run(ctx, dir, "symbolic-ref", "--short", "-q", "HEAD")
	switch {
	case err == nil:
		repo.Branch = branch
	case ExitCode(err) == 1:
	default:
		return Repo{}, fmt.Errorf("discover branch of %s: %w", dir, err)
	}
	return repo, nil
}

func resolve(p string) (string, error) {
	abs, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", p, err)
	}
	return abs, nil
}

func notRepoOr(err error, dir string) error {
	var ge *Error
	if errors.As(err, &ge) && strings.Contains(ge.Stderr, notRepoMessage) {
		return fmt.Errorf("%w: %s", ErrNotRepo, dir)
	}
	return fmt.Errorf("discover %s: %w", dir, err)
}
