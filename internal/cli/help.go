package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

const (
	flagHelpLong  = "--help"
	flagHelpShort = "-h"
	argsEnd       = "--"
	helpCommand   = "help"
)

// exitText describes one exit code of a command.
type exitText struct {
	text string
	code int
}

// commandDoc is the help of one command.
type commandDoc struct {
	synopsis string
	about    string
	exits    []exitText
	// flagged commands read their flags through a flag set, which supplies the flag lines.
	flagged bool
}

var (
	exitOKText    = exitText{text: "success", code: ExitOK}
	exitErrorText = exitText{text: "error; the message on stderr starts with `collab: `", code: ExitError}
)

func commandDocs() map[string]commandDoc {
	return map[string]commandDoc{
		"start": {
			synopsis: "<id> --scope <prefix> [--scope ...] [--gate <name> ...] [--owner <name>] [--allow-protected]", flagged: true,
			about: "Claims the path prefixes for a new task and records the base branch. " +
				"--allow-protected approves changes to the protected paths (config `protect:` and .collab.yaml) and journals protect-approved; only the coordinator passes it. " +
				"It creates the branch agent/<id> and its worktree, and writes the task record under <git common dir>/collab. " +
				"It prints the worktree path on stdout.",
			exits: []exitText{exitOKText, {text: "error, for example a scope that another live task holds", code: ExitError}},
		},
		"adopt": {
			synopsis: "<id> --branch <ref> --scope <prefix> [--scope ...] [--gate <name> ...] [--owner <name>] [--fetch <remote>] [--propose]", flagged: true,
			about: "Registers a branch made outside `collab start` as a task, so it gets the scope check, the revert guard, the checks, the gates and serial landing. " +
				"It claims the path prefixes, records the merge base of <ref> and the base branch as the task base, " +
				"and creates the branch agent/<id> at <ref> with its worktree. " +
				"It refuses a branch that changes paths outside the scope, shares no history with the base branch, or is already merged. " +
				"For a branch from another clone, pass --fetch <remote> with --branch <branch>: it runs `git fetch <remote> <branch>` and adopts the fetched tip. The scope stays explicit and required. " +
				"--propose (or `--scope propose`) prints a candidate scope and exits without adopting: " +
				"the shortest prefix of each changed path that no live task clashes with. Review it, then pass it as --scope. " +
				"The revert guard window starts at the merge base, so changes on the base branch between the merge base and the time the branch was made are not protected for this task. " +
				"It prints the worktree path on stdout; continue with `collab sync` and `collab submit`.",
			exits: []exitText{exitOKText, {text: "error, for example an out-of-scope path or a scope that another live task holds", code: ExitError}},
		},
		"submit": {
			synopsis: "[<id>] [--supersedes <sha>:<path> ... --reason <text>]", flagged: true,
			about: "Checks that the task worktree has the task branch checked out, is clean and that its commits stay inside the scope; a path outside it is refused with the command that fixes it. " +
				"It then marks the task queued in the registry and records the submitted commit and the waivers.",
			exits: []exitText{exitOKText, exitErrorText},
		},
		"sync": {
			synopsis: "[<id>]", flagged: true,
			about: "Rebases the task branch onto the base branch. It rewrites the task branch in its worktree. " +
				"It refuses a worktree without the task branch checked out, and a merge commit that holds changes of its own. " +
				"On a conflict it stops inside the rebase and lists the base commits that touch each conflicted file. " +
				"After a clean rebase the gate result is stale: run `collab verify` before `collab submit`.",
			exits: []exitText{exitOKText, exitErrorText, {text: "the rebase stopped with conflicts", code: ExitIncomplete}},
		},
		"abandon": {
			synopsis: "[--remove [--discard]] <id>", flagged: true,
			about: "Releases the scope of a task and marks it abandoned in the registry. " +
				"The worktree and the branch stay on disk unless you pass --remove; `collab doctor` prints the commands that remove them. " +
				"--remove deletes the worktree and the branch after the state change. " +
				"It moves the ignored files that `keep` covers to <git common dir>/collab/kept/<id> first. " +
				"It refuses uncommitted changes and commits that are not on the base branch; --discard drops them. " +
				"If another session holds the task as a handoff, it prints the message that tells that session to stop. " +
				"The write guard then denies edits in that worktree.",
			exits: []exitText{exitOKText, exitErrorText},
		},
		"scope": {
			synopsis: "add|rm <id> <prefix>... [--allow-protected]", flagged: true,
			about: "Changes the scope of a task that has not been submitted, or that came back as conflict or rejected. " +
				"`add` claims more prefixes and refuses one that another live task holds; a prefix under a shared path never clashes. " +
				"`rm` drops prefixes and refuses one that covers a path the task branch already changes, and refuses to drop the last prefix. " +
				"A prefix that overlaps a protected path is refused unless the task is approved: rerun with --allow-protected. " +
				"`collab scope add <id> --allow-protected` with no prefix only approves, and it also works on a queued task. " +
				"Any other change to a queued task is refused: run `collab unsubmit` first, or wait for the landing. " +
				"The hooks read the new scope on their next call.",
			exits: []exitText{exitOKText, {text: "error, for example a prefix that another live task holds", code: ExitError}},
		},
		"gate": {
			synopsis: "add <id> <name>...",
			about: "Adds extra gates to a task that has not been submitted, or that came back as conflict or rejected. " +
				"A name is a key of extra_gates in .collab.yaml on the base branch; an unknown name is refused. " +
				"verify and land run these gates after the gates of the config, together with those that gate_paths requires for the changed paths. " +
				"With require_green on, submit needs a green record of this same list of gates; it runs none of them.",
			exits: []exitText{exitOKText, {text: "error, for example an unknown gate name", code: ExitError}},
		},
		"retry": {
			synopsis: "[<id>]", flagged: true,
			about: "Runs `collab sync`, then `collab verify`, then `collab submit` for a task that came back rejected or in conflict, and prints each step. " +
				"It stops at the first step that does not pass and never submits a head that failed verify.",
			exits: []exitText{exitOKText, exitErrorText, {text: "the rebase conflicted or verify failed", code: ExitIncomplete}},
		},
		"intake": {
			synopsis: "[--remote <name>] [--pattern <glob>] [--adopt] [--owner <name>]", flagged: true,
			about: "Lists the remote branches that match the glob (path.Match: `*` stops at `/`; default: the patterns of the `intake:` config). " +
				"For each it prints the proposed scope, the live tasks that hold its paths, merge conflicts with live tasks and whether it touches protected paths. " +
				"It fetches branch objects and changes no ref and no task. " +
				"With --adopt it adopts the branches that an `intake:` rule covers, with the scope of the rule. " +
				"It refuses a branch that touches a protected path or leaves the scope, adopts at most the rule's `max` (default 5) per run, " +
				"skips a branch already adopted at the same commit, and journals intake-adopted. " +
				"Config comes from the base branch tip.",
			exits: []exitText{exitOKText, exitErrorText, {text: "with --adopt, a branch was refused", code: ExitIncomplete}},
		},
		"unsubmit": {
			synopsis: "<id>", flagged: true,
			about: "Takes a queued task out of the landing queue and makes it active again. " +
				"Submit it again to queue it at the back. A land run does not block it: only the task that is landing right now is refused.",
			exits: []exitText{exitOKText, exitErrorText},
		},
		"queue": {
			synopsis: "move <id> first|last|after <other-id>", flagged: true,
			about: "Changes the place of a queued task in the landing queue by rewriting its queue time. " +
				"A land run lists the queue again after each task, so a move takes effect during a run. " +
				"It refuses the task that is landing right now and a task that is not queued.",
			exits: []exitText{exitOKText, exitErrorText},
		},
		"verify": {
			synopsis: "[--ahead] [<id>]", flagged: true,
			about: "Runs the checks and the gates of a landing in the task worktree and writes a green record for the head, the base tip and the gate list. " +
				"It refuses a dirty worktree, and a branch that lacks the base tip (run `collab sync` first). " +
				"With reuse_green on, `collab land` skips the gates when the base tip has not moved since the record. " +
				"With require_green on, `collab submit` needs the record. " +
				"--ahead reads the head that the landing in progress made, rebases the task onto it in a throwaway worktree, and records the result against that head. " +
				"The record matches a later landing only when the base reaches exactly that head, so a failed landing ahead leaves it unused.",
			exits: []exitText{exitOKText, exitErrorText, {text: "a check or gate failed, or --ahead found a conflict with the landing in progress", code: ExitIncomplete}},
		},
		"land": {
			synopsis: "[--wait] [<id>...]", flagged: true,
			about: "Lands every queued task on the base branch in queue order, or only the named tasks in the order given. " +
				"For each task it rebases in a temporary worktree, runs the checks and the gates, and fast-forwards the base. " +
				"It updates the task records, appends to the journal and removes the worktree of each landed task. " +
				"A task submitted while the run works lands in the same run. A named task that is unknown or not queued is an error before any landing. " +
				"With verify_ahead: auto in .collab.yaml, the run also verifies the next queued task in the background while a task runs its gates, and prints one line per ahead event. " +
				"It skips that run when the 1-minute load average reaches verify_ahead_max_load, and it cancels the run when the landing ahead fails.",
			exits: []exitText{exitOKText, exitErrorText, {text: "a task conflicted, was rejected or bounced", code: ExitIncomplete}},
		},
		"status": {
			synopsis: "[--json] [--all]", flagged: true,
			about: "Lists the live tasks with their base branch, and the landing queue. " +
				"It shows the warnings of the config, the protected-path approval of each task, and the revert-guard findings waived for it. " +
				"It reports commits that reached the base outside collab land. " +
				"While a handoff offer is open, it first releases the offers that expired or lost their receiver, " +
				"and it can delete the records of sessions that ended. It changes nothing else.",
			exits: []exitText{exitOKText, exitErrorText},
		},
		"radar": {
			synopsis: "[--quiet]", flagged: true,
			about: "Lists the live tasks whose changes conflict, and the tasks that fell behind the base branch. " +
				"It changes nothing on disk.",
			exits: []exitText{exitOKText, {text: "error; with --quiet every error exits 0", code: ExitError}},
		},
		"doctor": {
			synopsis: "", flagged: true,
			about: "Lists leftover worktrees, branches and directories, and problems in the registry, the journal and the hooks. " +
				"For each finding it prints the command that clears it. It removes nothing.",
			exits: []exitText{{text: "no findings", code: ExitOK}, exitErrorText, {text: "at least one finding", code: ExitIncomplete}},
		},
		"check-write": {
			synopsis: "<path>", flagged: true,
			about: "Editor hook. It answers whether a write to the path is inside the scope of the task of the current directory. " +
				"It changes nothing on disk and fails open on an internal error.",
			exits: []exitText{
				{text: "the write is allowed, or an internal error occurred (a warning goes to stderr)", code: ExitOK},
				{text: "usage error", code: ExitError}, {text: "the write is denied; the reason goes to stderr", code: ExitDenied},
			},
		},
		"check-commit": {
			synopsis: "[--merge]", flagged: true,
			about: "Git pre-commit hook. It checks the staged paths against the scope of the task of the current directory. " +
				"With --merge it is the pre-merge-commit hook: it denies a merge commit on the base branch that does not come from `collab land`. " +
				"It changes nothing on disk and fails open on an internal error.",
			exits: []exitText{
				{text: "the commit is allowed, or an internal error occurred (a warning goes to stderr)", code: ExitOK},
				{text: "usage error", code: ExitError}, {text: "the commit is denied; the reason goes to stderr", code: ExitDenied},
			},
		},
		"hook": {
			synopsis: "pre-write|pre-worktree|session-start|prompt|stop|session-end|stop-failure",
			about: "Claude Code hooks. Each reads the hook JSON on stdin. " +
				"pre-write and pre-worktree are PreToolUse hooks that print a deny response on stdout. " +
				"pre-write (Edit, Write, NotebookEdit) denies a write outside the scope, and in the worktree of a withdrawn, expired or lost handoff. " +
				"pre-worktree (Agent, Bash, EnterWorktree) denies a worktree made outside `collab start` in an enabled repository: " +
				"an agent call with worktree isolation, a new EnterWorktree, and `git worktree add` without --detach. " +
				"The PreToolUse hooks change nothing on disk. " +
				"The others tell the sessions of a repository about each other, for the accounts listed in `git config collab.peers`. " +
				"session-start (SessionStart) and prompt (UserPromptSubmit) record the session and print the other sessions and their claimed paths; " +
				"prompt prints only when that text changed. stop-failure (StopFailure) marks the session as unavailable, stop (Stop) clears the mark " +
				"and marks the session idle when no background task runs, " +
				"and session-end (SessionEnd) removes the record. " +
				"session-start, prompt and stop also release the handoff offers that expired or lost their receiver. " +
				"Every hook fails open on an internal error.",
			exits: []exitText{{text: "allowed, denied with a JSON response, done, or an internal error", code: ExitOK}, {text: "usage error", code: ExitError}},
		},
		"hooks": {
			synopsis: "install [--local] [--git [--global] [--force]] [--dry-run]", flagged: true,
			about: "Installs the hooks that ship with this binary. " +
				"`install` merges the Claude Code hooks into settings.json of CLAUDE_CONFIG_DIR, else $HOME/.claude; " +
				"with --local into .claude/settings.local.json of the main checkout. " +
				"It keeps the other keys and hooks, updates an older collab entry, and follows a symlink. " +
				"`install --git` writes pre-commit, pre-merge-commit and post-commit into the hooks directory that git uses for this repository. " +
				"With --global it writes them into the global or system core.hooksPath, and sets the global one to $HOME/.config/git/hooks when both are unset. " +
				"A hook of another tool stops the install and stays, unless you pass --force. A hook that already runs its collab command stays. " +
				"It prints each file.",
			exits: []exitText{exitOKText, {text: "usage error, a settings file that is not valid, or a hook of another tool", code: ExitError}},
		},
		"statusline": {
			synopsis: "[install [--global] [--force]]",
			about: "Prints one line about the repository of the session directory, for the Claude Code status line. " +
				"It reads the status line JSON on stdin and uses workspace.current_dir, else cwd, else the working directory. " +
				"The line shows only non-zero parts: rejected, conflicting and held tasks, the landing in progress with its age, " +
				"the queue length, the offers that wait, the live tasks and the sessions by state. " +
				"It fits COLUMNS minus 4 and drops the last parts first. " +
				"Outside a collab repository it prints nothing. It changes nothing and takes no lock. " +
				"`install` adds it to .claude/settings.local.json of the main checkout; `install --global` adds it to settings.json of CLAUDE_CONFIG_DIR, else $HOME/.claude. " +
				"It keeps the other keys and follows a symlink. It prints the file that changed. " +
				"Another status line stays unless you pass --force.",
			exits: []exitText{
				{text: "done, also when there is nothing to print", code: ExitOK},
				{text: "usage error, or install refused the settings file", code: ExitError},
			},
		},
		"peers": {
			synopsis: "[away|back]", flagged: true,
			about: "Lists the sessions that the session hooks recorded for this repository: the label, the state (idle, busy, away or unavailable) " +
				"and whether the account opted in to handoff (`git config collab.handoff`). " +
				"`away` marks the calling session as not available for a handoff, and `back` removes the mark. " +
				"Both find the calling session by CLAUDE_CODE_MESSAGING_SOCKET, so they work only inside a recorded session.",
			exits: []exitText{exitOKText, {text: "error, for example away outside a recorded session", code: ExitError}},
		},
		"handoff": {
			synopsis: "<id> [--scope <prefix> ...] [--gate <name> ...] [--brief <file|->] | accept <id> | decline <id>", flagged: true,
			about: "Hands a task to another Claude Code session of this repository. " +
				"With --scope, the first form claims the scope, creates the task for the session that is idle longest and prints its address and the message to send it. " +
				"Without --scope, <id> is an active task that this session holds: the receiver carries it on in the same worktree and branch, " +
				"and this session cannot edit there. " +
				"When none is idle and the account is listed in `git config collab.spawn`, it opens a new session that accepts the offer itself (see `collab spawn`). " +
				"--brief reads 1 to 8000 bytes of instructions from a file, or from stdin with `-`. " +
				"Without it, the offer tells the receiver to ask the sender. " +
				"`accept` prints the brief, the worktree and the address of the sender; only the receiver can run it, within 5 minutes. " +
				"`decline` releases the task and keeps its worktree. A carried task goes back to the sender and stays active. " +
				"Every form needs a recorded session. All forms except `decline` also need its account in `git config collab.peers` and `collab.handoff`.",
			exits: []exitText{exitOKText, {text: "error, for example no session can take the task", code: ExitError}},
		},
		"spawn": {
			synopsis: "<config dir>", flagged: true,
			about: "Opens a new Claude Code session of another account in a Rex or tmux pane, without moving the focus. " +
				"The calling and the new account must be listed in `git config collab.spawn`, `collab.peers` and `collab.handoff`. " +
				"The new session gets these flags of the calling one: --dangerously-skip-permissions, --allow-dangerously-skip-permissions, " +
				"--permission-mode, --model, --effort, --settings and --add-dir. " +
				"It refuses a caller that restricts its session, for example with --disallowedTools or --safe-mode, " +
				"and a command that does not run under the claude process of its session. " +
				"A spawned session cannot spawn or hand off. handoff.max_spawned in .collab.yaml limits the live ones; by default there is no limit. " +
				"It needs a recorded session and never answers a prompt of the new one.",
			exits: []exitText{exitOKText, {text: "error, for example no Rex or tmux terminal", code: ExitError}},
		},
		"retire": {
			synopsis: "--session <id> [--after <duration>] [--idle]", flagged: true,
			about: "Ends a session that collab started, after the wait, with one SIGTERM. The stop hook starts it. " +
				"It keeps the session unless all of these hold: the session still waits since the same moment, it has " +
				"no open offer and no unfinished or queued task, and the process of its socket is the claude process that started. " +
				"It also keeps a session without a task that got a prompt. " +
				"A session that ran out of usage takes no place in handoff.max_spawned. " +
				"It ends unless an offer to it is open or it still owns a task. " +
				"With --idle, unfinished offered work does not keep it: that work is released or returned first. " +
				"A session that a user opened is never ended.",
			exits: []exitText{exitOKText, {text: "error, for example an unknown session id", code: ExitError}},
		},
		"version": {
			synopsis: "",
			about:    "Prints the version of collab. It changes nothing on disk.",
			exits:    []exitText{exitOKText, {text: "an argument was given", code: ExitError}},
		},
		helpCommand: {
			synopsis: "[<command>]",
			about: "Prints the list of commands, or the help of one command. " +
				"`collab <command> --help` and `collab <command> -h` print the same help.",
			exits: []exitText{exitOKText, {text: "unknown command", code: ExitError}},
		},
	}
}

// pingExempt lists the commands that send no adoption ping: the editor and git hooks run on every write and commit.
func pingExempt(name string, args []string) bool {
	if name == "radar" {
		return quietRadar(name, args)
	}
	return slices.Contains([]string{"check-write", "check-commit", "hook", "version", "retire", "statusline"}, name)
}

func quietRadar(name string, args []string) bool {
	if name != "radar" {
		return false
	}
	quiet := false
	for _, a := range args {
		if a == argsEnd {
			break
		}
		// The forms that the flag set accepts for a bool flag; the last one wins.
		flagName, value, set := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		if strings.HasPrefix(a, "-") && flagName == "quiet" {
			on, err := strconv.ParseBool(value)
			quiet = !set || (err == nil && on)
		}
	}
	return quiet
}

// versionExempt lists the commands that never stop on an old git: the hooks must stay fast and fail open, and doctor reports it as a finding.
func versionExempt(name string) bool {
	return slices.Contains([]string{"check-write", "check-commit", "hook", "version", helpCommand, "doctor", "statusline"}, name)
}

// valueFlags names the flags of any command that take the next argument as their value.
var valueFlags = []string{
	"after", "branch", "brief", "fetch", "gate", "owner", "pattern", "reason", "remote", "scope", "session", "supersedes",
}

// wantsHelp reports whether args ask for help; a "--" ends the search.
func wantsHelp(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == argsEnd {
			return false
		}
		if name := strings.TrimLeft(a, "-"); name != a && slices.Contains(valueFlags, name) {
			// A help flag that follows --scope as a separate argument asks for help.
			if name != "scope" {
				i++
			}
			continue
		}
		if a == flagHelpLong || a == flagHelpShort {
			return true
		}
	}
	return false
}

// commandHelp prints the help of the command name, or an error for an unknown one.
func (a *app) commandHelp(ctx context.Context, name string) int {
	doc, ok := commandDocs()[name]
	if !ok {
		a.printf(a.env.Stderr, errPrefix+"unknown command %q\n", name)
		a.help(a.env.Stderr)
		return ExitError
	}
	if doc.flagged {
		a.helping = true
		return commands()[name](a, ctx, []string{flagHelpShort})
	}
	a.writeHelp(a.env.Stdout, name, nil)
	return ExitOK
}

func (a *app) writeHelp(w io.Writer, name string, fs *flag.FlagSet) {
	doc := commandDocs()[name]
	usage := "usage: collab " + name
	if doc.synopsis != "" {
		usage += " " + doc.synopsis
	}
	a.printf(w, "%s\n\n%s\n\nFlags:\n", usage, doc.about)
	tw := tabwriter.NewWriter(w, 0, 0, tabPad, ' ', 0)
	if fs != nil {
		fs.VisitAll(func(f *flag.Flag) {
			label, desc := flag.UnquoteUsage(f)
			if label != "" {
				label = " <" + label + ">"
			}
			a.printf(tw, "  --%s%s\t%s\n", f.Name, label, desc)
		})
	}
	a.printf(tw, "  %s, %s\tprint this help\n", flagHelpShort, flagHelpLong)
	if err := tw.Flush(); err != nil {
		a.printf(a.env.Stderr, "%s%v\n", warnPrefix, err)
	}
	a.printf(w, "\nExit codes:\n")
	for _, e := range doc.exits {
		a.printf(w, "  %d  %s\n", e.code, e.text)
	}
}

// requireGit stops with a one-line error when the installed git is older than the minimum.
func (a *app) requireGit(ctx context.Context) error {
	v, err := gitx.InstalledVersion(ctx, a.env.Git, a.env.Dir)
	if err != nil {
		return err
	}
	if !v.Supported() {
		return fmt.Errorf("git %s found; collab needs git %s or later", v, gitx.MinVersion())
	}
	return nil
}
