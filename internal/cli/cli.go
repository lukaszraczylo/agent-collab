// Package cli implements the collab command line on top of the logic packages.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/spawn"
)

// Exit codes of Run.
const (
	ExitOK         = 0
	ExitError      = 1
	ExitDenied     = 2
	ExitIncomplete = 3
)

const (
	errPrefix   = "collab: "
	warnPrefix  = "collab: warning: "
	lineJoin    = "; "
	shortSHALen = 8
	enableHint  = "this repository has no " + config.FileName + "; commit a " + config.FileName + " to the base branch to enable collab"
)

// version is set with -ldflags -X.
var version = "dev"

// Env holds everything Run needs from the process, so tests can run the CLI in-process.
type Env struct {
	Git gitx.Runner
	Sh  cmdx.Runner
	// Exec runs, detaches and ends processes; nil uses the real ones.
	Exec   spawn.System
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Getenv reads one environment variable.
	Getenv func(string) string
	// Now supplies timestamps.
	Now func() time.Time
	// Ping sends the adoption ping with the release version; nil sends nothing.
	Ping func(version string)
	// Dir is the working directory.
	Dir string
	// PID is this process, where the walk to the calling session starts; 0 means os.Getpid.
	PID int
}

type app struct {
	env     Env
	helping bool
}

type handler func(a *app, ctx context.Context, args []string) int

// Run executes one collab command line and returns the process exit code.
func Run(ctx context.Context, env Env, args []string) int {
	a := &app{env: env.withDefaults()}
	if len(args) == 0 {
		return a.help(a.env.Stdout)
	}
	name, rest := args[0], args[1:]
	switch name {
	case flagHelpShort, flagHelpLong:
		return a.help(a.env.Stdout)
	case helpCommand:
		return a.helpCmd(ctx, rest)
	}
	h, ok := commands()[name]
	if !ok {
		a.printf(a.env.Stderr, errPrefix+"unknown command %q\n", name)
		a.help(a.env.Stderr)
		return ExitError
	}
	if wantsHelp(rest) {
		return a.commandHelp(ctx, name)
	}
	quiet := quietRadar(name, rest)
	if !versionExempt(name) {
		if err := a.requireGit(ctx); err != nil {
			if quiet {
				return ExitOK
			}
			return a.fail(err)
		}
	}
	if a.env.Ping != nil && !pingExempt(name, rest) {
		a.env.Ping(version)
	}
	code := h(a, ctx, rest)
	// The post-commit hook runs quiet radar, which must not fail it.
	if quiet {
		return ExitOK
	}
	return code
}

func (e Env) withDefaults() Env {
	if e.Stdin == nil {
		e.Stdin = strings.NewReader("")
	}
	if e.Stdout == nil {
		e.Stdout = io.Discard
	}
	if e.Stderr == nil {
		e.Stderr = io.Discard
	}
	if e.Getenv == nil {
		e.Getenv = func(string) string { return "" }
	}
	if e.Now == nil {
		e.Now = time.Now
	}
	if e.Exec == nil {
		e.Exec = spawn.Exec{}
	}
	if e.PID == 0 {
		e.PID = os.Getpid()
	}
	return e
}

func commands() map[string]handler {
	return map[string]handler{
		"start":        (*app).startCmd,
		"adopt":        (*app).adoptCmd,
		"submit":       (*app).submitCmd,
		"sync":         (*app).syncCmd,
		"retry":        (*app).retryCmd,
		"intake":       (*app).intakeCmd,
		"abandon":      (*app).abandonCmd,
		"scope":        (*app).scopeCmd,
		"unsubmit":     (*app).unsubmitCmd,
		"gate":         (*app).gateCmd,
		"queue":        (*app).queueCmd,
		"verify":       (*app).verifyCmd,
		"land":         (*app).landCmd,
		"status":       (*app).statusCmd,
		"radar":        (*app).radarCmd,
		"doctor":       (*app).doctorCmd,
		"check-write":  (*app).checkWriteCmd,
		"check-commit": (*app).checkCommitCmd,
		"hook":         (*app).hookCmd,
		"hooks":        (*app).hooksCmd,
		"peers":        (*app).peersCmd,
		"handoff":      (*app).handoffCmd,
		"spawn":        (*app).spawnCmd,
		"retire":       (*app).retireCmd,
		"statusline":   (*app).statuslineCmd,
		"version":      (*app).versionCmd,
	}
}

const usageText = `usage: collab <command> [arguments]

Commands:
  start <id> --scope <prefix> [--scope ...] [--gate <name> ...] [--owner <name>] [--allow-protected]
                          claim a scope and create a worktree; prints its path
  adopt <id> --branch <ref> --scope <prefix> [--scope ...] [--owner <name>] [--fetch <remote>] [--propose]
                          register a branch made outside collab start as a task; prints its worktree path
  intake [--remote <name>] [--pattern <glob>] [--adopt] [--owner <name>]
                          report remote branches with a proposed scope and clashes; --adopt takes those that the config allows
  submit [<id>] [--supersedes <sha>:<path> ... --reason <text>]
                          queue the task for landing
  sync [<id>]             rebase the task onto the base branch
  retry [<id>]            sync, verify, then submit; stops at the first step that fails
  abandon [--remove [--discard]] <id>
                          release the scope of a task; --remove deletes its worktree and branch
  scope add|rm <id> <prefix>... [--allow-protected]
                          widen or narrow the scope of a live task; add --allow-protected approves protected paths
  gate add <id> <name>... require extra gates of the config for a task
  unsubmit <id>           take a queued task out of the queue
  queue move <id> first|last|after <other-id>
                          change the landing order of a queued task
  verify [--ahead] [<id>] run the checks and gates now and record the result; --ahead builds on the landing in progress
  land [--wait] [<id>...] land the queued tasks, or only the named ones in that order
  status [--json] [--all] list tasks and the queue
  statusline              one line about the repository, for the Claude Code status line
  statusline install [--global] [--force]
                          add the status line to the Claude Code settings of this repository or account
  radar [--quiet]         list conflicts between live tasks
  doctor                  list leftovers and the command that clears each
  check-write <path>      editor hook: exit 2 when the write is denied
  check-commit            git hook: exit 2 when the commit is denied
  hook pre-write          Claude Code PreToolUse hook for Edit, Write and NotebookEdit; reads JSON on stdin
  hook pre-worktree       Claude Code PreToolUse hook for Agent, Bash and EnterWorktree
  hook session-start|prompt|stop|session-end|stop-failure
                          Claude Code session hooks that tell sessions about each other; read JSON on stdin
  hooks install [--local] [--dry-run]
                          add the Claude Code hooks to the settings of this account, or with --local to this repository
  hooks install --git [--global] [--force] [--dry-run]
                          install the git hooks for this repository, or with --global for every one
  peers [away|back]       list the sessions of this repository; away and back stop and allow handoffs to this session
  handoff <id> --scope <prefix> [--scope ...] [--gate <name> ...] [--brief <file|->]
                          create a task and offer it to an idle session
  handoff <id> [--gate <name> ...] [--brief <file|->]
                          offer a task that this session holds, for another to carry on
  handoff accept|decline <id>
                          take or refuse a task that another session offered to this one
  spawn <config dir>      open a session of that account in a new terminal pane, with the flags of this one
  retire --session <id> [--after <duration>] [--idle]
                          end a session that collab started, when its work ended
  version                 print the version
  help                    print this text

Worker loop (in the task worktree):
  1. collab start <id> --scope <prefix>   the coordinator claims the scope and prints the worktree
  2. edit and commit inside the scope
  3. collab sync                          rebase onto the base branch
  4. collab verify                        run the checks and gates
  5. collab submit                        queue the task for landing
  After a rejection, fix the cause, commit, and run collab retry (sync, verify, submit).

Exit codes: 0 ok, 1 error, 2 denied by a hook check, 3 incomplete.
`

func (a *app) help(w io.Writer) int {
	a.printf(w, "%s", usageText)
	return ExitOK
}

func (a *app) helpCmd(ctx context.Context, args []string) int {
	if wantsHelp(args) {
		return a.commandHelp(ctx, helpCommand)
	}
	switch len(args) {
	case 0:
		return a.help(a.env.Stdout)
	case 1:
		return a.commandHelp(ctx, args[0])
	default:
		return a.usageError("help takes at most one command")
	}
}

func (a *app) versionCmd(_ context.Context, args []string) int {
	return a.noArgs("version", args, func() int {
		a.printf(a.env.Stdout, "%s\n", version)
		return ExitOK
	})
}

func (a *app) noArgs(name string, args []string, fn func() int) int {
	if len(args) > 0 {
		return a.usageError("%s takes no arguments", name)
	}
	return fn()
}

// printf writes to w. A failed write to the process streams has no recovery, so it is dropped.
func (a *app) printf(w io.Writer, format string, v ...any) {
	_, _ = fmt.Fprintf(w, format, v...)
}

func (a *app) usageError(format string, v ...any) int {
	a.printf(a.env.Stderr, errPrefix+format+"\n", v...)
	return ExitError
}

// fail prints err as one line and returns ExitError.
func (a *app) fail(err error) int {
	msg := oneLine(err.Error())
	if errors.Is(err, config.ErrNotEnabled) {
		msg += " (" + enableHint + ")"
	}
	a.printf(a.env.Stderr, "%s%s\n", errPrefix, msg)
	return ExitError
}

// warn prints a warning for a hook-facing command that fails open.
func (a *app) warn(err error) int {
	a.printf(a.env.Stderr, "%s%s\n", warnPrefix, oneLine(err.Error()))
	return ExitOK
}

func oneLine(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' })
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, lineJoin)
}

func short(sha string) string {
	if len(sha) > shortSHALen {
		return sha[:shortSHALen]
	}
	return sha
}

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// newFlags returns a flag set that reports errors to Stderr with a one-line synopsis, and prints the full help to Stdout when help was asked for.
func (a *app) newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("collab "+name, flag.ContinueOnError)
	fs.SetOutput(a.env.Stderr)
	fs.Usage = func() {
		if a.helping {
			a.writeHelp(a.env.Stdout, name, fs)
			return
		}
		a.printf(a.env.Stderr, "usage: collab %s %s\n", name, commandDocs()[name].synopsis)
	}
	return fs
}

// parse reads flags that can follow positional arguments, and returns the positional ones.
// ok is false when the caller must return code.
func parse(fs *flag.FlagSet, args []string) (pos []string, code int, ok bool) {
	rest := args
	for len(rest) > 0 {
		if rest[0] == "--" {
			return append(pos, rest[1:]...), ExitOK, true
		}
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, ExitOK, false
			}
			return nil, ExitError, false
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	return pos, ExitOK, true
}

// session is the repository context of a command that needs collab enabled.
type session struct {
	cfg  *config.Config
	reg  *registry.FS
	repo gitx.Repo
}

func (a *app) open(ctx context.Context) (session, error) {
	repo, err := gitx.Discover(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return session{}, fmt.Errorf("locate repository: %w", err)
	}
	var cfg *config.Config
	if repo.Top != "" {
		cfg, err = config.LoadFile(repo.Top)
	} else {
		cfg, err = config.LoadRef(ctx, a.env.Git, repo.CommonDir, "HEAD")
	}
	if err != nil {
		return session{}, fmt.Errorf("load config: %w", err)
	}
	return session{repo: repo, cfg: cfg, reg: a.registry(repo.CommonDir)}, nil
}

func (a *app) registry(commonDir string) *registry.FS {
	reg := registry.NewFS(commonDir)
	reg.Now = a.env.Now
	return reg
}
