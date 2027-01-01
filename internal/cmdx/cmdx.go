// Package cmdx runs the shell commands a repository lists in .collab.yaml.
package cmdx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// killGrace bounds the wait for output pipes that children of a command keep open.
const killGrace = time.Second

// groupPoll is the interval at which Run checks that a cancelled command's process group has exited.
const groupPoll = 10 * time.Millisecond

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

// Tee is a Runner that can also copy the command's output to a writer while it runs.
type Tee interface {
	Runner
	RunTee(ctx context.Context, dir, command string, w io.Writer) (Result, error)
}

// Sh runs commands with `sh -c`. Env is appended to os.Environ().
type Sh struct {
	Env []string
}

// EnvRunner is a Runner that can return a copy of itself with extra environment entries.
type EnvRunner interface {
	Runner
	WithEnv(extra []string) Runner
}

// WithEnv returns r with extra added to every command, or r itself when r is not an EnvRunner.
// The result is a copy: r is never changed, so a shared runner stays safe across tasks.
func WithEnv(r Runner, extra []string) Runner {
	if e, ok := r.(EnvRunner); ok {
		return e.WithEnv(extra)
	}
	return r
}

// WithEnv implements EnvRunner. Later entries win over earlier ones.
func (s Sh) WithEnv(extra []string) Runner {
	env := make([]string, 0, len(s.Env)+len(extra))
	env = append(append(env, s.Env...), extra...)
	return Sh{Env: env}
}

// Run implements Runner.
func (s Sh) Run(ctx context.Context, dir, command string) (Result, error) {
	return s.RunTee(ctx, dir, command, nil)
}

// RunTee implements Tee. A nil w only captures. Writes to w are serialised.
func (s Sh) RunTee(ctx context.Context, dir, command string, w io.Writer) (Result, error) {
	// #nosec G204 -- the command line comes from the repository's tracked .collab.yaml on the base branch.
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), s.Env...)
	cmd.WaitDelay = killGrace
	// The shell leads its own group, so a signal to the group reaches every child.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return signalGroup(cmd.Process.Pid, syscall.SIGTERM) }
	var buf bytes.Buffer
	var sink io.Writer = &buf
	if w != nil {
		sink = io.MultiWriter(&buf, w)
	}
	// One writer for both streams keeps their output interleaved in a single copy.
	cmd.Stdout, cmd.Stderr = sink, sink
	err := cmd.Run()
	out := buf.Bytes()
	if ctxErr := ctx.Err(); ctxErr != nil {
		// A context that ends before the start leaves no process to reap.
		if cmd.Process != nil {
			reapGroup(cmd.Process.Pid)
		}
		return Result{Output: string(out), Code: -1}, fmt.Errorf("run %q: %w", command, ctxErr)
	}
	// ErrWaitDelay means the command passed and a child of it still holds the output pipe.
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return Result{Output: string(out)}, nil
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if exit.ExitCode() < 0 {
			// The shell died before its children, which would go on working in dir.
			if kerr := signalGroup(cmd.Process.Pid, syscall.SIGTERM); kerr != nil {
				err = errors.Join(err, kerr)
			}
			reapGroup(cmd.Process.Pid)
			return Result{Output: string(out), Code: -1}, fmt.Errorf("run %q: %w", command, err)
		}
		return Result{Output: string(out), Code: exit.ExitCode()}, nil
	}
	return Result{}, fmt.Errorf("run %q: %w", command, err)
}

func signalGroup(pgid int, sig syscall.Signal) error {
	if err := syscall.Kill(-pgid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// reapGroup gives the group killGrace to exit after SIGTERM, then sends SIGKILL.
func reapGroup(pgid int) {
	for end := time.Now().Add(killGrace); time.Now().Before(end); time.Sleep(groupPoll) {
		if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
			return
		}
	}
	_ = signalGroup(pgid, syscall.SIGKILL)
}
