// Package cmdx runs the shell commands a repository lists in .collab.yaml.
package cmdx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// killGrace bounds the wait for output pipes that a cancelled command's children keep open.
const killGrace = time.Second

// Result is the outcome of a command that started.
type Result struct {
	Output string // stdout and stderr, interleaved
	Code   int
}

// Runner runs one shell command line in dir. A non-zero exit is a Result, not an error.
// A command that the context or a signal ended is an error, because its output is incomplete.
type Runner interface {
	Run(ctx context.Context, dir, command string) (Result, error)
}

// Sh runs commands with `sh -c`. Env is appended to os.Environ().
type Sh struct {
	Env []string
}

// Run implements Runner.
func (s Sh) Run(ctx context.Context, dir, command string) (Result, error) {
	// #nosec G204 -- the command line comes from the repository's tracked .collab.yaml on the base branch.
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), s.Env...)
	cmd.WaitDelay = killGrace
	out, err := cmd.CombinedOutput()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Result{Output: string(out), Code: -1}, fmt.Errorf("run %q: %w", command, ctxErr)
	}
	if err == nil {
		return Result{Output: string(out)}, nil
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if exit.ExitCode() < 0 {
			return Result{Output: string(out), Code: -1}, fmt.Errorf("run %q: %w", command, err)
		}
		return Result{Output: string(out), Code: exit.ExitCode()}, nil
	}
	return Result{}, fmt.Errorf("run %q: %w", command, err)
}
