// Command collab coordinates parallel coding agents in one git clone.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/oss-telemetry"
)

const (
	telemetryProject = "agent-collab"
	telemetryWait    = 2 * time.Second
)

// gitEnv keeps git from opening an editor or a prompt; the queue continues rebases non-interactively.
var gitEnv = []string{"GIT_EDITOR=true", "GIT_TERMINAL_PROMPT=0"}

func main() {
	os.Exit(run())
}

func run() int {
	defer telemetry.Wait(telemetryWait)
	ctx, stop := signalContext()
	defer stop()
	dir, err := os.Getwd()
	if err != nil {
		_, _ = os.Stderr.WriteString("collab: " + err.Error() + "\n")
		return cli.ExitError
	}
	return cli.Run(ctx, cli.Env{
		Git: gitx.Exec{Env: gitEnv}, Sh: cmdx.Sh{}, Stdin: stdin{ctx: ctx, file: os.Stdin}, Stdout: os.Stdout, Stderr: os.Stderr,
		Dir: dir, Getenv: os.Getenv, Now: nil,
		Ping: func(version string) { telemetry.Send(telemetryProject, version) },
	}, os.Args[1:])
}

// signalContext is cancelled by the first stop signal, so the command cleans up; only a second SIGINT kills.
func signalContext() (context.Context, context.CancelFunc) {
	// kept stays caught after stop: a supervisor or a closing terminal can repeat TERM or HUP during the cleanup.
	// SIGPIPE makes a write to a closed pipe an error and not an exit. Not Ignore: gates would inherit it.
	kept := []os.Signal{syscall.SIGPIPE, syscall.SIGTERM}
	// Notify would turn an ignored SIGHUP on again, and nohup must keep its effect.
	if !signal.Ignored(syscall.SIGHUP) {
		kept = append(kept, syscall.SIGHUP)
	}
	signal.Notify(make(chan os.Signal, 1), kept...)
	ctx, stop := signal.NotifyContext(context.Background(), append(kept[1:], os.Interrupt)...)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

// stdin is a file whose reads end with ctx, so one signal stops a command that waits for input.
type stdin struct {
	ctx  context.Context
	file *os.File
}

// Read implements io.Reader. A read that ctx ends leaves its goroutine blocked until the process exits.
func (s stdin) Read(p []byte) (int, error) {
	type result struct {
		err  error
		data []byte
	}
	done := make(chan result, 1)
	// The goroutine owns its buffer, because p belongs to the caller again after a cancel.
	buf := make([]byte, len(p))
	go func() {
		n, err := s.file.Read(buf)
		done <- result{data: buf[:n], err: err}
	}()
	select {
	case r := <-done:
		return copy(p, r.data), r.err
	case <-s.ctx.Done():
		return 0, s.ctx.Err()
	}
}

// Stat lets the status line tell a terminal from a pipe.
func (s stdin) Stat() (os.FileInfo, error) { return s.file.Stat() }
