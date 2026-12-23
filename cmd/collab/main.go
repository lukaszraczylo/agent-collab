// Command collab coordinates parallel coding agents in one git clone.
package main

import (
	"context"
	"os"
	"os/signal"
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	dir, err := os.Getwd()
	if err != nil {
		_, _ = os.Stderr.WriteString("collab: " + err.Error() + "\n")
		return cli.ExitError
	}
	return cli.Run(ctx, cli.Env{
		Git: gitx.Exec{Env: gitEnv}, Sh: cmdx.Sh{}, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Dir: dir, Getenv: os.Getenv, Now: nil,
		Ping: func(version string) { telemetry.Send(telemetryProject, version) },
	}, os.Args[1:])
}
