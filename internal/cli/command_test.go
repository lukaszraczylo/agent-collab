package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func hookInput(path string) string {
	data, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "Edit",
		"tool_input":      map[string]any{"file_path": path, "old_string": "a", "new_string": "b"},
	})
	if err != nil {
		panic(err) // the input is a fixed map of strings
	}
	return string(data)
}

func TestHookPreWrite(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	inScope := filepath.Join(wt, "pkg", "a", "x.go")
	outOfScope := filepath.Join(wt, "other", "x.go")
	baseFile := filepath.Join(h.repo.Dir, "pkg", "a", "x.go")

	t.Run("deny prints the PreToolUse deny response", func(t *testing.T) {
		t.Parallel()
		for _, path := range []string{outOfScope, baseFile} {
			r := h.cli(h.repo.Dir, hookInput(path), "hook", "pre-write")
			assert.Equal(t, cli.ExitOK, r.code, r.err)
			assert.Empty(t, r.err)
			var got struct {
				HookSpecificOutput map[string]string `json:"hookSpecificOutput"`
			}
			require.NoError(t, json.Unmarshal([]byte(r.out), &got), r.out)
			assert.Equal(t, "PreToolUse", got.HookSpecificOutput["hookEventName"])
			assert.Equal(t, "deny", got.HookSpecificOutput["permissionDecision"])
			assert.NotEmpty(t, got.HookSpecificOutput["permissionDecisionReason"])
			assert.Len(t, got.HookSpecificOutput, 3)
		}
	})
	t.Run("allow prints nothing", func(t *testing.T) {
		t.Parallel()
		r := h.cli(wt, hookInput(inScope), "hook", "pre-write")
		assert.Equal(t, cli.ExitOK, r.code)
		assert.Empty(t, r.out)
		assert.Empty(t, r.err)
	})
	t.Run("missing path prints nothing", func(t *testing.T) {
		t.Parallel()
		for _, stdin := range []string{"{}", `{"tool_input":{}}`} {
			r := h.cli(h.repo.Dir, stdin, "hook", "pre-write")
			assert.Equal(t, cli.ExitOK, r.code, stdin)
			assert.Empty(t, r.out, stdin)
			assert.Empty(t, r.err, stdin)
		}
	})
	t.Run("bad input is allowed with a warning", func(t *testing.T) {
		t.Parallel()
		for _, stdin := range []string{"", "not json", `{"tool_input":"x"}`} {
			r := h.cli(h.repo.Dir, stdin, "hook", "pre-write")
			assert.Equal(t, cli.ExitOK, r.code, stdin)
			assert.Empty(t, r.out, stdin)
			assert.Contains(t, r.err, "hook input is not JSON", stdin)
		}
	})
}

func TestCheckWriteAndCommit(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")

	t.Run("write denied exits 2 with the reason", func(t *testing.T) {
		t.Parallel()
		r := h.cli(wt, "", "check-write", "other/x.go")
		assert.Equal(t, cli.ExitDenied, r.code)
		assert.Contains(t, r.err, "other/x.go")
		assert.Empty(t, r.out)
	})
	t.Run("relative path in scope is allowed", func(t *testing.T) {
		t.Parallel()
		r := h.cli(wt, "", "check-write", "pkg/a/x.go")
		assert.Equal(t, cli.ExitOK, r.code, r.err)
	})
	t.Run("commit outside scope is denied", func(t *testing.T) {
		t.Parallel()
		h2 := newCollab(t)
		wt2 := h2.start("a", "pkg/a")
		require.NoError(t, os.MkdirAll(filepath.Join(wt2, "other"), dirMode))
		require.NoError(t, os.WriteFile(filepath.Join(wt2, "other", "x.txt"), []byte("x"), fileMode))
		h2.gitIn(wt2, "add", "other/x.txt")
		r := h2.cli(wt2, "", "check-commit")
		assert.Equal(t, cli.ExitDenied, r.code, r.out+r.err)
		assert.Contains(t, r.err, "other/x.txt")
	})
}

func TestHooksFailOpenOnBrokenConfig(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("live", "pkg/live")
	h.commitIn(h.repo.Dir, "break the config", map[string]string{".collab.yaml": "base: [\n"})
	tests := []struct {
		name   string
		stdin  string
		args   []string
		silent bool
	}{
		{name: "radar quiet", args: []string{"radar", "--quiet"}, silent: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := h.cli(h.repo.Dir, tc.stdin, tc.args...)
			assert.Equal(t, cli.ExitOK, r.code)
			assert.Empty(t, r.out)
			if tc.silent {
				assert.Empty(t, r.err)
				return
			}
			assert.True(t, strings.HasPrefix(r.err, "collab: warning: "), r.err)
			assert.Equal(t, 1, strings.Count(strings.TrimRight(r.err, "\n"), "\n")+1, "one line")
		})
	}
	t.Run("start fails closed", func(t *testing.T) {
		t.Parallel()
		r := h.cli(h.repo.Dir, "", "start", "a", "--scope", "docs")
		assert.Equal(t, cli.ExitError, r.code)
	})
}

func TestRadar(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wtA := h.start("a", "pkg/a")
	wtB := h.start("b", "pkg/b")
	h.commitIn(wtA, "a", map[string]string{"shared.txt": "line1\na\nline3\n"})
	r := h.base("radar", "--quiet")
	assert.Equal(t, cli.ExitOK, r.code)
	assert.Empty(t, r.out)
	assert.Empty(t, r.err, "no conflicting pair")

	r = h.base("radar", "--quiet", "stray")
	assert.Equal(t, cli.ExitOK, r.code, "the post-commit hook must not fail")
	r = h.withGit(&versionGit{Runner: h.git, out: "git version 2.30.0"}).base("radar", "--quiet")
	assert.Equal(t, cli.ExitOK, r.code, r.err)
	assert.Empty(t, r.err)

	for _, quiet := range []string{"-quiet", "--quiet=true", "-quiet=1"} {
		r = h.base("radar", quiet, "stray")
		assert.Equal(t, cli.ExitOK, r.code, quiet)
	}
	r = h.base("radar", "--quiet=false", "stray")
	assert.Equal(t, cli.ExitError, r.code)

	h.commitIn(wtB, "b", map[string]string{"shared.txt": "line1\nb\nline3\n"})
	h.gitIn(h.repo.Dir, "config", "collab.landing", "true")
	r = h.base("radar", "--quiet")
	assert.Equal(t, cli.ExitOK, r.code)
	assert.Empty(t, r.err, "silent during a rebase of land")
	h.gitIn(h.repo.Dir, "config", "collab.landing", "false")
	r = h.base("radar", "--quiet")
	assert.Contains(t, r.err, "shared.txt", "only a true value silences it")
	h.gitIn(h.repo.Dir, "config", "--unset", "collab.landing")
	r = h.base("radar", "--quiet")
	assert.Equal(t, cli.ExitOK, r.code)
	assert.Empty(t, r.out)
	assert.Contains(t, r.err, "shared.txt")

	r = h.base("radar")
	assert.Equal(t, cli.ExitOK, r.code)
	assert.Contains(t, r.out, "conflict: a and b: shared.txt")
}

func TestStatus(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.start("b", "pkg/b")
	h.mustOK(h.base("abandon", "b"))
	h.start("c", "pkg/c")

	t.Run("json shape", func(t *testing.T) {
		t.Parallel()
		r := h.mustOK(h.base("status", "--json"))
		var got struct {
			Tasks []map[string]any `json:"tasks"`
			Queue []string         `json:"queue"`
		}
		require.NoError(t, json.Unmarshal([]byte(r.out), &got), r.out)
		require.Len(t, got.Tasks, 2)
		assert.Equal(t, []string{"a"}, got.Queue)
		first := got.Tasks[0]
		assert.Equal(t, "a", first["id"])
		assert.Equal(t, "queued", first["state"])
		assert.Equal(t, testUser, first["owner"])
		assert.Equal(t, []any{"pkg/a"}, first["scope"])
		assert.Contains(t, first, "age_seconds")
		assert.Equal(t, "c", got.Tasks[1]["id"])
	})
	t.Run("all includes abandoned", func(t *testing.T) {
		t.Parallel()
		r := h.mustOK(h.base("status", "--json", "--all"))
		var got struct {
			Tasks []struct{ ID string } `json:"tasks"`
		}
		require.NoError(t, json.Unmarshal([]byte(r.out), &got))
		assert.Len(t, got.Tasks, 3)
	})
	t.Run("empty lists are arrays", func(t *testing.T) {
		t.Parallel()
		h2 := newCollab(t)
		r := h2.mustOK(h2.base("status", "--json"))
		assert.JSONEq(t, `{"tasks":[],"queue":[],"unjournalled_commits":[]}`, r.out)
	})
	t.Run("text shows the queue", func(t *testing.T) {
		t.Parallel()
		r := h.mustOK(h.base("status"))
		assert.Contains(t, r.out, "TASK")
		assert.Contains(t, r.out, "queue:\n  1. a")
		assert.NotContains(t, r.out, "pkg/b")
	})
}

func TestStatusShowsRejectedDetail(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.todo": "x\n"})
	require.Equal(t, cli.ExitIncomplete, h.base("land").code)
	r := h.mustOK(h.base("status"))
	assert.Contains(t, r.out, "a: rejected")
	assert.Contains(t, r.out, "pkg/a/x.todo")
}

func TestOwnerResolution(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		owner string
		env   map[string]string
		flag  []string
	}{
		{name: "USER fallback", env: map[string]string{"USER": "u"}, owner: "u"},
		{name: "COLLAB_OWNER beats USER", env: map[string]string{"USER": "u", "COLLAB_OWNER": "c"}, owner: "c"},
		{name: "flag beats both", env: map[string]string{"USER": "u", "COLLAB_OWNER": "c"}, flag: []string{"--owner", "f"}, owner: "f"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newCollab(t)
			h.env = tc.env
			h.mustOK(h.base(append([]string{"start", "a", "--scope", "pkg/a"}, tc.flag...)...))
			r := h.mustOK(h.base("status", "--json"))
			var got struct {
				Tasks []struct{ Owner string } `json:"tasks"`
			}
			require.NoError(t, json.Unmarshal([]byte(r.out), &got))
			require.Len(t, got.Tasks, 1)
			assert.Equal(t, tc.owner, got.Tasks[0].Owner)
		})
	}
}

func TestStartPrintsOnlyThePathOnStdout(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	r := h.mustOK(h.base("start", "a", "--scope", "pkg/a", "--scope", "pkg/z"))
	assert.Equal(t, filepath.Join(h.repo.Dir, ".worktrees", "a")+"\n", r.out)
	assert.Contains(t, r.err, "agent/a")
	assert.DirExists(t, strings.TrimSpace(r.out))
}

func TestDoctorReportsAbandonedWorktreeWithoutRemovingIt(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	h.mustOK(h.base("abandon", "a"))

	r := h.base("doctor")

	assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
	assert.Contains(t, r.out, "orphan-worktree: "+wt)
	assert.Contains(t, r.out, "fix: git worktree remove '"+wt+"'")
	assert.Contains(t, r.out, "fix: git branch -d 'agent/a'")
	assert.DirExists(t, wt)
	assert.NotEmpty(t, h.gitIn(h.repo.Dir, "branch", "--list", "agent/a"))
}

func TestLandEmptyQueue(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	r := h.base("land")
	assert.Equal(t, cli.ExitOK, r.code, r.err)
	assert.Equal(t, "queue is empty\n", r.out)
}

func TestExitCodes(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	notRepo := t.TempDir()
	tests := []struct {
		name   string
		dir    string
		outHas string
		errHas string
		args   []string
		code   int
	}{
		{name: "no arguments", args: nil, code: cli.ExitOK, outHas: "usage: collab"},
		{name: "help", args: []string{"help"}, code: cli.ExitOK, outHas: "usage: collab"},
		{name: "short help flag", args: []string{"-h"}, code: cli.ExitOK, outHas: "usage: collab"},
		{name: "long help flag", args: []string{"--help"}, code: cli.ExitOK, outHas: "usage: collab"},
		{name: "unknown command", args: []string{"bogus"}, code: cli.ExitError, errHas: "usage: collab"},
		{name: "version", args: []string{"version"}, code: cli.ExitOK, outHas: "dev"},
		{name: "start without id", args: []string{"start"}, code: cli.ExitError, errHas: "collab: start needs"},
		{name: "start without scope", args: []string{"start", "a"}, code: cli.ExitError, errHas: "collab: "},
		{name: "start with bad id", args: []string{"start", "A B", "--scope", "x"}, code: cli.ExitError, errHas: "invalid task id"},
		{name: "start unknown flag", args: []string{"start", "a", "--nope"}, code: cli.ExitError, errHas: "nope"},
		{name: "start help flag", args: []string{"start", "-h"}, code: cli.ExitOK, outHas: "usage: collab start"},
		{name: "submit supersedes without reason", args: []string{"submit", "a", "--supersedes", "abc1234:f"}, code: cli.ExitError, errHas: "--reason"},
		{name: "submit malformed supersedes", args: []string{"submit", "a", "--supersedes", "abc1234", "--reason", "r"}, code: cli.ExitError, errHas: "<sha>:<path>"},
		{name: "submit unknown task", args: []string{"submit", "ghost"}, code: cli.ExitError, errHas: "task not found"},
		{name: "abandon without id", args: []string{"abandon"}, code: cli.ExitError, errHas: "collab: abandon needs"},
		{name: "check-write without path", args: []string{"check-write"}, code: cli.ExitError, errHas: "collab: check-write needs"},
		{name: "hook without subcommand", args: []string{"hook"}, code: cli.ExitError, errHas: "collab: "},
		{name: "land with arguments", args: []string{"land", "x"}, code: cli.ExitError, errHas: "collab: land takes"},
		{name: "status outside a repository", dir: notRepo, args: []string{"status"}, code: cli.ExitError, errHas: "collab: "},
		{name: "radar outside a repository", dir: notRepo, args: []string{"radar"}, code: cli.ExitError, errHas: "collab: "},
		{name: "radar quiet outside a repository", dir: notRepo, args: []string{"radar", "--quiet"}, code: cli.ExitOK},
		{name: "check-commit outside a repository", dir: notRepo, args: []string{"check-commit"}, code: cli.ExitOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := tc.dir
			if dir == "" {
				dir = h.repo.Dir
			}
			r := h.cli(dir, "", tc.args...)
			assert.Equal(t, tc.code, r.code, r.out+r.err)
			assert.Contains(t, r.out, tc.outHas)
			assert.Contains(t, r.err, tc.errHas)
			if tc.code == cli.ExitError {
				assert.Empty(t, r.out)
			}
		})
	}
}

func TestCheckCommitMerge(t *testing.T) {
	t.Parallel()
	h := newCollab(t)

	r := h.base("check-commit", "--merge")
	assert.Equal(t, cli.ExitOK, r.code, "no live task: "+r.err)

	wt := h.start("live", "pkg/live")
	r = h.base("check-commit", "--merge")
	assert.Equal(t, cli.ExitDenied, r.code, r.out+r.err)
	assert.Contains(t, r.err, "merge denied: merges onto main go through `collab land`")

	r = h.cli(wt, "", "check-commit", "--merge")
	assert.Equal(t, cli.ExitOK, r.code, "task worktree: "+r.err)

	r = h.base("check-commit", "extra")
	assert.Equal(t, cli.ExitError, r.code)
}

func worktreeHookInput(tool, cwd string, toolInput map[string]any) string {
	data, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       tool,
		"cwd":             cwd,
		"tool_input":      toolInput,
	})
	if err != nil {
		panic(err) // the input is a fixed map of strings
	}
	return string(data)
}

func TestHookPreWorktree(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	plain := t.TempDir()
	cases := []struct {
		name   string
		stdin  string
		reason string
	}{
		{"bad agent with worktree isolation", worktreeHookInput("Agent", h.repo.Dir, map[string]any{"isolation": "worktree", "prompt": "x"}), "isolation"},
		{"bad legacy Task tool name", worktreeHookInput("Task", h.repo.Dir, map[string]any{"isolation": "worktree"}), "isolation"},
		{"bad new EnterWorktree", worktreeHookInput("EnterWorktree", h.repo.Dir, map[string]any{"name": "x"}), "EnterWorktree"},
		{"bad git worktree add", worktreeHookInput("Bash", h.repo.Dir, map[string]any{"command": "git worktree add -b x ../x"}), "git worktree add"},
		{"bad git -C from another directory", worktreeHookInput("Bash", plain, map[string]any{"command": "git -C " + h.repo.Dir + " worktree add ../x"}), "git worktree add"},
		{"good agent without isolation", worktreeHookInput("Agent", h.repo.Dir, map[string]any{"prompt": "x"}), ""},
		{"good agent with remote isolation", worktreeHookInput("Agent", h.repo.Dir, map[string]any{"isolation": "remote"}), ""},
		{"good EnterWorktree into an existing path", worktreeHookInput("EnterWorktree", h.repo.Dir, map[string]any{"path": "/some/worktree"}), ""},
		{"good detached add", worktreeHookInput("Bash", h.repo.Dir, map[string]any{"command": "git worktree add --detach /tmp/probe"}), ""},
		{"good other command", worktreeHookInput("Bash", h.repo.Dir, map[string]any{"command": "git worktree list"}), ""},
		{"good words inside a commit message", worktreeHookInput("Bash", h.repo.Dir, map[string]any{"command": `git commit -m "use git worktree add"`}), ""},
		{"good directory outside any repository", worktreeHookInput("Agent", plain, map[string]any{"isolation": "worktree"}), ""},
		{"good add in a repository that is not enabled", worktreeHookInput("Bash", h.repo.Dir, map[string]any{"command": "cd " + plain + " && git worktree add x"}), ""},
		{"edge empty input", "", ""},
		{"edge not json", "not json", ""},
		{"edge tool input is not an object", `{"tool_name":"Bash","tool_input":"x"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := h.cli(h.repo.Dir, tc.stdin, "hook", "pre-worktree")
			assert.Equal(t, cli.ExitOK, r.code, r.err)
			if json.Valid([]byte(tc.stdin)) && tc.name != "edge tool input is not an object" {
				assert.Empty(t, r.err)
			} else {
				assert.Contains(t, r.err, "hook input is not JSON")
			}
			if tc.reason == "" {
				assert.Empty(t, r.out)
				return
			}
			var got struct {
				HookSpecificOutput map[string]string `json:"hookSpecificOutput"`
			}
			require.NoError(t, json.Unmarshal([]byte(r.out), &got), r.out)
			assert.Equal(t, "deny", got.HookSpecificOutput["permissionDecision"])
			assert.Contains(t, got.HookSpecificOutput["permissionDecisionReason"], tc.reason)
			assert.Contains(t, got.HookSpecificOutput["permissionDecisionReason"], "collab start")
		})
	}
	t.Run("bad unknown subcommand is a usage error", func(t *testing.T) {
		t.Parallel()
		r := h.cli(h.repo.Dir, "", "hook", "pre-nothing")
		assert.Equal(t, cli.ExitError, r.code)
	})
}

func TestSyncPrintsStaleGateNote(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	h.commitIn(wt, "work", map[string]string{"pkg/a/x.txt": "x\n"})

	r := h.mustOK(h.cli(wt, "", "sync"))

	assert.Contains(t, r.out, "gate result is stale: run collab verify (or your gate) before collab submit")
}

func TestRetry(t *testing.T) {
	t.Parallel()
	t.Run("good syncs, verifies and submits", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		wt := h.start("a", "pkg/a")
		h.commitIn(wt, "work", map[string]string{"pkg/a/x.txt": "x\n"})

		r := h.cli(wt, "", "retry")

		require.Equal(t, cli.ExitOK, r.code, r.out+r.err)
		assert.Regexp(t, `(?s)retry: sync.*retry: verify.*green.*retry: submit.*a: queued at`, r.out)
		got, err := registryAt(h).Get("a")
		require.NoError(t, err)
		assert.Equal(t, "queued", string(got.State))
	})
	t.Run("bad failing gate is never submitted", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		wt := h.start("a", "pkg/a")
		h.commitIn(wt, "work", map[string]string{"pkg/a/x.txt": "use missing\n"})

		r := h.cli(wt, "", "retry", "a")

		assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
		assert.Contains(t, r.out, "retry: verify")
		assert.Contains(t, r.out, "not submitted")
		assert.NotContains(t, r.out, "retry: submit")
		got, err := registryAt(h).Get("a")
		require.NoError(t, err)
		assert.Equal(t, "active", string(got.State))
	})
	t.Run("bad two ids", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		assert.Equal(t, cli.ExitError, h.base("retry", "a", "b").code)
	})
}

func TestStatusShowsWaiversFlagsAndWarnings(t *testing.T) {
	t.Parallel()
	h := newHarness(t, configYAML+"gatez: 1\n", map[string]string{"gate.sh": gateScript, "shared.txt": sharedSeed, "pkg/.keep": ""})
	h.mustOK(h.base("start", "a", "--scope", "pkg/a", "--allow-protected"))
	h.mustOK(h.base("start", "b", "--scope", "pkg/b"))
	require.NoError(t, registryAt(h).Journal(registry.Entry{
		Event: queue.EventWaived, Task: "a",
		Fields: map[string]string{queue.FieldCommit: "0123456789abcdef", queue.FieldPath: "pkg/a/old.go", queue.FieldReason: "moved on purpose"},
	}))

	text := h.mustOK(h.base("status"))

	assert.True(t, strings.HasPrefix(text.out, "collab: warning: .collab.yaml: line "), text.out)
	assert.Contains(t, text.out, `unknown key "gatez"`)
	assert.Contains(t, text.out, "a: allow-protected set")
	assert.Contains(t, text.out, "a: waived pkg/a/old.go at 01234567: moved on purpose")
	assert.NotContains(t, text.out, "b: allow-protected")

	var rep struct {
		Warnings []string `json:"config_warnings"`
		Tasks    []struct {
			ID     string `json:"id"`
			Waived []struct {
				Commit, Path, Reason string
			} `json:"waived"`
			AllowProtected bool `json:"allow_protected"`
		} `json:"tasks"`
	}
	js := h.mustOK(h.base("status", "--json"))
	require.NoError(t, json.Unmarshal([]byte(js.out), &rep))
	require.Len(t, rep.Warnings, 1)
	require.Len(t, rep.Tasks, 2)
	assert.True(t, rep.Tasks[0].AllowProtected)
	require.Len(t, rep.Tasks[0].Waived, 1)
	assert.Equal(t, "pkg/a/old.go", rep.Tasks[0].Waived[0].Path)
	assert.False(t, rep.Tasks[1].AllowProtected)
	assert.Empty(t, rep.Tasks[1].Waived)
}

func TestDoctorReportsConfigWarning(t *testing.T) {
	t.Parallel()
	h := newHarness(t, configYAML+"gatez: 1\n", map[string]string{"gate.sh": gateScript, "shared.txt": sharedSeed, "pkg/.keep": ""})

	r := h.base("doctor")

	assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
	assert.Contains(t, r.out, "config-warning: .collab.yaml: ")
	assert.Contains(t, r.out, "fix: fix or remove the key in .collab.yaml")
}
