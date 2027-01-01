// Package gitx runs git behind an interface and discovers repository layout.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

// cancelGrace is how long git gets to clean up after SIGINT before it is killed.
const cancelGrace = 10 * time.Second

// pinned overrides the user settings that change what git reports to the checks.
var pinned = []string{
	"-c", "status.showUntrackedFiles=normal",
	"-c", "log.showSignature=false",
	"-c", "diff.interHunkContext=0",
	"-c", "diff.submodule=short",
	"-c", "diff.ignoreSubmodules=none",
}

// droppedEnv overrides the diff context from outside the command line.
const droppedEnv = "GIT_DIFF_OPTS="

// ErrNotRepo is returned by Discover when dir is not inside a git repository.
var ErrNotRepo = errors.New("not a git repository")

// Runner runs git commands.
type Runner interface {
	// Run executes git with args in dir and returns stdout without trailing newlines.
	Run(ctx context.Context, dir string, args ...string) (string, error)
}

// InputRunner is a Runner that can also feed git on stdin.
type InputRunner interface {
	Runner
	// RunInput is Run with stdin as the input of git.
	RunInput(ctx context.Context, dir, stdin string, args ...string) (string, error)
}

// Error describes a git invocation that exited non-zero.
type Error struct {
	Stdout string
	Stderr string
	Args   []string
	Code   int
}

// Error implements error.
func (e *Error) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(e.Stdout)
	}
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.Args, " "), e.Code, msg)
}

// ExitCode returns the exit code of a wrapped *Error, or -1 when err holds none.
func ExitCode(err error) int {
	var ge *Error
	if errors.As(err, &ge) {
		return ge.Code
	}
	return -1
}

// Exec runs the real git binary.
type Exec struct {
	// Env is appended to os.Environ(), so later entries win.
	Env []string
}

// Run implements Runner.
func (e Exec) Run(ctx context.Context, dir string, args ...string) (string, error) {
	return e.run(ctx, dir, nil, args)
}

// RunInput implements InputRunner.
func (e Exec) RunInput(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	return e.run(ctx, dir, strings.NewReader(stdin), args)
}

func (e Exec) run(ctx context.Context, dir string, stdin io.Reader, args []string) (string, error) {
	// The binary name is fixed; only arguments vary and they never pass through a shell.
	cmd := exec.CommandContext(ctx, "git", slices.Concat(pinned, args)...) // #nosec G204 -- fixed binary, no shell
	cmd.Dir = dir
	cmd.Stdin = stdin
	cmd.Env = slices.DeleteFunc(append(os.Environ(), e.Env...), func(kv string) bool { return strings.HasPrefix(kv, droppedEnv) })
	// SIGINT lets git remove its lock files; SIGKILL would leave them behind.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGINT) }
	cmd.WaitDelay = cancelGrace
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := strings.TrimRight(stdout.String(), "\n")
	if err == nil {
		return out, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), ctxErr)
	}
	// Git passed, but a child of one of its hooks still holds the output pipe.
	if errors.Is(err, exec.ErrWaitDelay) {
		return out, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out, &Error{Args: args, Stdout: out, Stderr: stderr.String(), Code: ee.ExitCode()}
	}
	return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
}

// DiffNames lists the paths that git diff reports for args, with a rename as both paths.
// It lists submodule changes that the ignore key of .gitmodules would hide.
func DiffNames(ctx context.Context, r Runner, dir string, args ...string) ([]string, error) {
	list := []string{"diff", "--name-only", "--no-renames", "--no-ext-diff", "--ignore-submodules=none", "-z"}
	out, err := r.Run(ctx, dir, append(list, args...)...)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(c rune) bool { return c == 0 }), nil
}

// ChangedPaths returns the paths that differ between two commits; a rename counts both paths.
func ChangedPaths(ctx context.Context, r Runner, dir, from, to string) ([]string, error) {
	paths, err := DiffNames(ctx, r, dir, from, to, "--")
	if err != nil {
		return nil, fmt.Errorf("list changes from %s to %s: %w", from, to, err)
	}
	return paths, nil
}
