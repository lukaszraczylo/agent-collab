package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	hookEventPreToolUse = "PreToolUse"
	decisionDeny        = "deny"
	maxHookInputBytes   = 1 << 20
	// A Write call carries the whole file, so the guard input has a higher limit.
	maxToolInputBytes = 64 << 20
	subPreWrite       = "pre-write"
	subPreWorktree    = "pre-worktree"
	toolBash          = "Bash"
	toolEnterWorktree = "EnterWorktree"
	isolationWorktree = "worktree"
	failOpenOn        = "1"
	hookUsage         = "usage: collab hook pre-write|pre-worktree|session-start|prompt|stop|session-end|stop-failure"
)

// preToolUseInput is the part of the Claude Code PreToolUse hook input that collab reads.
type preToolUseInput struct {
	SessionID string `json:"session_id"`
	ToolName  string `json:"tool_name"`
	Cwd       string `json:"cwd"`
	ToolInput struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
		Command      string `json:"command"`
		Isolation    string `json:"isolation"`
		Path         string `json:"path"`
	} `json:"tool_input"`
}

type denyOutput struct {
	HookSpecificOutput denyBody `json:"hookSpecificOutput"`
}

type denyBody struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason"`
}

func openRegistry(commonDir string) registry.Registry { return registry.NewFS(commonDir) }

// failOpen reports a broken-config denial that the operator turned off with COLLAB_HOOK_FAIL_OPEN=1.
func (a *app) failOpen(d hook.Decision) bool {
	return d.Broken && a.env.Getenv(hook.EnvFailOpen) == failOpenOn
}

func (a *app) printWarnings(d hook.Decision) {
	seen := map[string]bool{}
	for _, w := range d.Warnings {
		if !seen[w] {
			seen[w] = true
			a.printf(a.env.Stderr, "%s%s\n", warnPrefix, oneLine(w))
		}
	}
}

func (a *app) absPath(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(a.env.Dir, p)
}

func (a *app) checkWriteCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("check-write")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) != 1 {
		return a.usageError("check-write needs exactly one path")
	}
	d, err := hook.CheckWrite(ctx, a.env.Git, openRegistry, a.absPath(pos[0]))
	if err != nil {
		return a.warn(err)
	}
	if a.failOpen(d) {
		return a.warn(errors.New(d.Reason))
	}
	a.printWarnings(d)
	if d.Allow {
		return ExitOK
	}
	a.printf(a.env.Stderr, "%s\n", d.Reason)
	return ExitDenied
}

func (a *app) checkCommitCmd(ctx context.Context, args []string) int {
	fs := a.newFlags("check-commit")
	merge := fs.Bool("merge", false, "check a merge commit; for the git pre-merge-commit hook")
	pos, code, ok := parse(fs, args)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return a.usageError("check-commit takes no arguments")
	}
	judge := hook.CheckCommitBy
	if *merge {
		judge = hook.CheckMergeBy
	}
	d, err := judge(ctx, a.env.Git, openRegistry, a.env.Dir,
		hook.Caller{Socket: a.env.Getenv(messagingSocketEnv), Session: a.callerSession})
	if err != nil {
		return a.warn(err)
	}
	if a.failOpen(d) {
		return a.warn(errors.New(d.Reason))
	}
	a.printWarnings(d)
	if d.Allow {
		return ExitOK
	}
	a.printf(a.env.Stderr, "%s\n", d.Reason)
	return ExitDenied
}

func (a *app) hookCmd(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return a.usageError(hookUsage)
	}
	switch args[0] {
	case subPreWrite, subPreWorktree:
	case subSessionStart, subPrompt, subStop, subSessionEnd, subStopFailure:
		return a.peerHook(ctx, args[0])
	default:
		return a.usageError(hookUsage)
	}
	data, err := io.ReadAll(io.LimitReader(a.env.Stdin, maxToolInputBytes+1))
	if err != nil {
		return a.warn(err)
	}
	if len(data) > maxToolInputBytes {
		return a.denyTool(fmt.Sprintf("denied: the hook input is over %d MiB, so collab cannot check it", maxToolInputBytes>>20))
	}
	var in preToolUseInput
	if err := json.Unmarshal(data, &in); err != nil {
		return a.warn(fmt.Errorf("hook input is not JSON, so nothing is checked: %w", err))
	}
	// Another Stop hook can block a stop, so a tool call shows that the session still works.
	if err := a.markBusy(in); err != nil {
		a.warn(err)
	}
	judge := a.judgeWrite
	if args[0] == subPreWorktree {
		judge = a.judgeWorktree
	}
	d, err := judge(ctx, in)
	if err != nil {
		return a.warn(err)
	}
	if a.failOpen(d) {
		return a.warn(errors.New(d.Reason))
	}
	a.printWarnings(d)
	if d.Allow {
		return ExitOK
	}
	return a.denyTool(d.Reason)
}

func (a *app) denyTool(reason string) int {
	return a.writeHookOutput(denyOutput{HookSpecificOutput: denyBody{
		HookEventName: hookEventPreToolUse, PermissionDecision: decisionDeny, PermissionDecisionReason: reason,
	}})
}

// markBusy removes the idle mark of the calling session. It runs on each tool call, so it starts no git process.
func (a *app) markBusy(in preToolUseInput) error {
	if a.env.Getenv(messagingSocketEnv) == "" || in.SessionID == "" {
		return nil
	}
	dir := a.env.Dir
	if in.Cwd != "" {
		dir = a.absPath(in.Cwd)
	}
	common, ok, err := hook.FindCommonDir(dir)
	if err != nil || !ok {
		return err
	}
	store := peers.NewStore(common)
	p, ok, err := store.Get(in.SessionID)
	if err != nil || !ok || p.IdleSince.IsZero() {
		return err
	}
	p.IdleSince, p.UpdatedAt = time.Time{}, a.env.Now()
	return store.Put(p)
}

// writeHookOutput prints the JSON response of a hook.
func (a *app) writeHookOutput(v any) int {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // the text holds `<id>`; the reader is not a browser
	if err := enc.Encode(v); err != nil {
		return a.warn(err)
	}
	a.printf(a.env.Stdout, "%s", out.String())
	return ExitOK
}

func (a *app) judgeWrite(ctx context.Context, in preToolUseInput) (hook.Decision, error) {
	path := cmp.Or(in.ToolInput.FilePath, in.ToolInput.NotebookPath)
	if path == "" {
		return hook.Decision{Allow: true}, nil
	}
	return hook.CheckWriteBy(ctx, a.env.Git, openRegistry, a.absPath(path), in.SessionID,
		a.env.Getenv(messagingSocketEnv))
}

// judgeWorktree denies the first worktree that the tool call would create outside collab.
// A directory that it cannot judge gets a warning, and the others are still judged.
func (a *app) judgeWorktree(ctx context.Context, in preToolUseInput) (hook.Decision, error) {
	cwd := a.env.Dir
	if in.Cwd != "" {
		cwd = a.absPath(in.Cwd)
	}
	var dirs []string
	src := hook.SourceAgent
	switch {
	case in.ToolName == toolBash:
		dirs, src = hook.WorktreeAddDirs(in.ToolInput.Command, cwd), hook.SourceGit
	case in.ToolName == toolEnterWorktree:
		if in.ToolInput.Path == "" {
			dirs, src = []string{cwd}, hook.SourceEnter
		}
	case in.ToolInput.Isolation == isolationWorktree:
		dirs = []string{cwd}
	}
	warned := map[string]bool{}
	for _, dir := range dirs {
		d, err := hook.CheckWorktree(ctx, a.env.Git, openRegistry, dir, src)
		if err == nil && a.failOpen(d) {
			err = errors.New(d.Reason)
		}
		switch {
		case err != nil:
			if !warned[err.Error()] {
				warned[err.Error()] = true
				a.warn(err)
			}
		case !d.Allow:
			return d, nil
		}
	}
	return hook.Decision{Allow: true}, nil
}
