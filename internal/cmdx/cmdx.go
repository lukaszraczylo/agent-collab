// Package cmdx runs the shell commands a repository lists in .collab.yaml.
package cmdx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

// Result is the outcome of a command that started.
type Result struct {
	Output string // stdout and stderr, interleaved
	Code   int
}

// Runner runs one shell command line in dir. A non-zero exit is a Result, not an error.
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
	out, err := cmd.CombinedOutput()
	if err == nil {
		return Result{Output: string(out)}, nil
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return Result{Output: string(out), Code: exit.ExitCode()}, nil
	}
	return Result{}, fmt.Errorf("run %q: %w", command, err)
}
