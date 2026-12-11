package cli

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"

	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	hookEventPreToolUse = "PreToolUse"
	decisionDeny        = "deny"
	maxHookInputBytes   = 1 << 20
	subPreWrite         = "pre-write"
)

// preToolUseInput is the part of the Claude Code PreToolUse hook input that collab reads.
type preToolUseInput struct {
	ToolInput struct {
		FilePath string `json:"file_path"`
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
	judge := hook.CheckCommit
	if *merge {
		judge = hook.CheckMerge
	}
	d, err := judge(ctx, a.env.Git, openRegistry, a.env.Dir)
	if err != nil {
		return a.warn(err)
	}
	if d.Allow {
		return ExitOK
	}
	a.printf(a.env.Stderr, "%s\n", d.Reason)
	return ExitDenied
}

func (a *app) hookCmd(ctx context.Context, args []string) int {
	if len(args) != 1 || args[0] != subPreWrite {
		return a.usageError("usage: collab hook pre-write")
	}
	data, err := io.ReadAll(io.LimitReader(a.env.Stdin, maxHookInputBytes))
	if err != nil {
		return a.warn(err)
	}
	var in preToolUseInput
	if json.Unmarshal(data, &in) != nil || in.ToolInput.FilePath == "" {
		return ExitOK
	}
	d, err := hook.CheckWrite(ctx, a.env.Git, openRegistry, a.absPath(in.ToolInput.FilePath))
	if err != nil {
		return a.warn(err)
	}
	if d.Allow {
		return ExitOK
	}
	out, err := json.Marshal(denyOutput{HookSpecificOutput: denyBody{
		HookEventName: hookEventPreToolUse, PermissionDecision: decisionDeny, PermissionDecisionReason: d.Reason,
	}})
	if err != nil {
		return a.warn(err)
	}
	a.printf(a.env.Stdout, "%s\n", out)
	return ExitOK
}
