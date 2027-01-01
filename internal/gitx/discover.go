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
	common, inside, top, err := locate(ctx, r, dir)
	if err != nil {
		return Repo{}, err
	}
	common, err = resolve(common)
	if err != nil {
		return Repo{}, err
	}
	repo := Repo{CommonDir: common}

	// Asked in the common dir: a linked worktree of a bare repository is not bare.
	bare, err := r.Run(ctx, common, "rev-parse", "--is-bare-repository")
	if err != nil {
		return Repo{}, fmt.Errorf("discover bare state of %s: %w", common, err)
	}
	repo.Bare = bare == "true"

	if inside {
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

// locate returns the common dir of dir, whether dir is inside a work tree, and then its top level.
// One git process answers all three, unless a path holds a newline.
func locate(ctx context.Context, r Runner, dir string) (common string, inside bool, top string, err error) {
	// Outside a work tree --show-toplevel fails after git printed the two answers before it.
	out, err := r.Run(ctx, dir, "rev-parse", "--is-inside-work-tree",
		"--path-format=absolute", "--git-common-dir", "--show-toplevel")
	var ge *Error
	if errors.As(err, &ge) {
		out = ge.Stdout
	}
	lines := strings.Split(out, "\n")
	switch {
	case err == nil && len(lines) == 3 && lines[0] == "true":
		return lines[1], true, lines[2], nil
	case ge != nil && len(lines) == 2 && lines[0] == "false":
		return lines[1], false, "", nil
	}
	return locateEach(ctx, r, dir)
}

// locateEach is locate with one git process for each answer.
func locateEach(ctx context.Context, r Runner, dir string) (common string, inside bool, top string, err error) {
	common, err = r.Run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", false, "", notRepoOr(err, dir)
	}
	answer, err := r.Run(ctx, dir, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		return "", false, "", fmt.Errorf("discover work tree of %s: %w", dir, err)
	}
	if answer != "true" {
		return common, false, "", nil
	}
	top, err = r.Run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false, "", fmt.Errorf("discover top level of %s: %w", dir, err)
	}
	return common, true, top, nil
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
