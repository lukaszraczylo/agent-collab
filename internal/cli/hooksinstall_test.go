package cli_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

const (
	preWriteCmd    = "command -v collab >/dev/null 2>&1 && collab hook pre-write || true"
	foreignHook    = "#!/bin/sh\necho other\n"
	foreignCommand = `{"type":"command","command":"other-guard"}`
)

var gitHookNames = []string{"pre-commit", "pre-merge-commit", "post-commit"}

// sandbox points HOME, CLAUDE_CONFIG_DIR and the global git config of h at temp paths.
type sandbox struct {
	*harness
	home      string
	config    string
	gitconfig string
}

func newSandbox(t *testing.T) sandbox {
	t.Helper()
	h := newCollab(t)
	// newCollab writes a stand-in pre-commit hook, which is not wanted here.
	require.NoError(t, os.Remove(filepath.Join(h.repo.Dir, ".git", "hooks", "pre-commit")))
	s := sandbox{harness: h, home: t.TempDir(), config: t.TempDir()}
	s.gitconfig = filepath.Join(s.home, ".gitconfig")
	h.env["HOME"] = s.home
	h.env["CLAUDE_CONFIG_DIR"] = s.config
	h.git = gitx.Exec{Env: append(slices.Clone(h.repo.Env),
		"HOME="+s.home, "XDG_CONFIG_HOME="+s.home, "CLAUDE_CONFIG_DIR="+s.config, "GIT_CONFIG_GLOBAL="+s.gitconfig)}
	return s
}

func (s sandbox) account() string { return filepath.Join(s.config, "settings.json") }

func exampleFile(t *testing.T, name string) string {
	t.Helper()
	return readSettings(t, filepath.Join("..", "..", "examples", "hooks", name))
}

type hookGroup struct {
	Matcher string            `json:"matcher"`
	Hooks   []json.RawMessage `json:"hooks"`
}

func hookGroups(t *testing.T, path, event string) []hookGroup {
	t.Helper()
	var settings struct {
		Hooks map[string][]hookGroup `json:"hooks"`
	}
	require.NoError(t, json.Unmarshal([]byte(readSettings(t, path)), &settings))
	return settings.Hooks[event]
}

// commandsByMatcher lists "<matcher> <command>" for each hook of the event.
func commandsByMatcher(t *testing.T, path, event string) []string {
	t.Helper()
	var out []string
	for _, g := range hookGroups(t, path, event) {
		for _, raw := range g.Hooks {
			var h struct {
				Command string `json:"command"`
			}
			require.NoError(t, json.Unmarshal(raw, &h))
			out = append(out, g.Matcher+" "+h.Command)
		}
	}
	return out
}

func preToolUse(matcher string, hooks ...string) string {
	return `{"hooks":{"PreToolUse":[{"matcher":"` + matcher + `","hooks":[` + strings.Join(hooks, ",") + `]}]}}`
}

func command(c string) string {
	data, err := json.Marshal(map[string]string{"type": "command", "command": c})
	if err != nil {
		panic(err)
	}
	return string(data)
}

const worktreeEntry = "Agent|Task|Bash|EnterWorktree command -v collab >/dev/null 2>&1 && collab hook pre-worktree || true"

func TestHooksInstallClaude(t *testing.T) {
	t.Parallel()

	t.Run("good missing file gets the example hooks", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)

		r := s.mustOK(s.base("hooks", "install"))

		assert.Equal(t, s.account()+"\n", r.out)
		assert.JSONEq(t, exampleFile(t, "claude-settings.json"), readSettings(t, s.account()))
	})
	t.Run("good second run changes nothing", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		s.mustOK(s.base("hooks", "install"))
		before := readSettings(t, s.account())

		r := s.mustOK(s.base("hooks", "install"))

		assert.Equal(t, "unchanged "+s.account()+"\n", r.out)
		assert.Equal(t, before, readSettings(t, s.account()))
	})
	t.Run("good HOME is used without CLAUDE_CONFIG_DIR", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		delete(s.env, "CLAUDE_CONFIG_DIR")

		s.mustOK(s.base("hooks", "install"))

		assert.FileExists(t, filepath.Join(s.home, ".claude", "settings.json"))
	})
	t.Run("good keeps other keys, other hooks and the mode", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		writeSettings(t, s.account(), `{"big":12345678901234567890,"hooks":{"Notification":[{"hooks":[`+foreignCommand+`]}],`+
			`"PreToolUse":[{"matcher":"Edit|Write|NotebookEdit","extra":1,"hooks":[`+foreignCommand+`]}]}}`)
		require.NoError(t, os.Chmod(s.account(), 0o640)) // #nosec G302 -- the test needs a mode that differs from the default

		s.mustOK(s.base("hooks", "install"))

		got := readSettings(t, s.account())
		assert.Contains(t, got, "12345678901234567890")
		assert.Contains(t, got, `"extra": 1`)
		assert.Equal(t, []string{" other-guard"}, commandsByMatcher(t, s.account(), "Notification"))
		assert.Equal(t, []string{
			"Edit|Write|NotebookEdit other-guard",
			"Edit|Write|NotebookEdit " + preWriteCmd,
			worktreeEntry,
		}, commandsByMatcher(t, s.account(), "PreToolUse"))
		info, err := os.Stat(s.account())
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o640), info.Mode().Perm())
	})

	updates := []struct {
		name string
		have string
		want []string
	}{
		{name: "good older matcher is widened", have: preToolUse("Edit|Write", command(preWriteCmd)),
			want: []string{"Edit|Write|NotebookEdit " + preWriteCmd, worktreeEntry}},
		{name: "good outdated command is replaced", have: preToolUse("Edit|Write|NotebookEdit", command("collab hook pre-write")),
			want: []string{"Edit|Write|NotebookEdit " + preWriteCmd, worktreeEntry}},
		{name: "good own matcher keeps an extra tool", have: preToolUse("Edit|Write|MultiEdit", command(preWriteCmd)),
			want: []string{"Edit|Write|MultiEdit|NotebookEdit " + preWriteCmd, worktreeEntry}},
		{name: "good wider matcher stays", have: preToolUse("*", command(preWriteCmd)),
			want: []string{"* " + preWriteCmd, worktreeEntry}},
		{name: "bad shared narrow matcher is not widened", have: preToolUse("Edit|Write", foreignCommand, command(preWriteCmd)),
			want: []string{"Edit|Write other-guard", "Edit|Write|NotebookEdit " + preWriteCmd, worktreeEntry}},
		{name: "edge chained command stays and the missing tool is added", have: preToolUse("Edit|Write", command("collab hook pre-write && other-guard")),
			want: []string{"Edit|Write collab hook pre-write && other-guard", "NotebookEdit " + preWriteCmd, worktreeEntry}},
	}
	for _, tt := range updates {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newSandbox(t)
			writeSettings(t, s.account(), tt.have)

			s.mustOK(s.base("hooks", "install"))

			assert.Equal(t, tt.want, commandsByMatcher(t, s.account(), "PreToolUse"))
			r := s.mustOK(s.base("hooks", "install"))
			assert.Equal(t, "unchanged "+s.account()+"\n", r.out)
		})
	}

	kept := []string{
		"/opt/homebrew/bin/collab hook pre-write",
		"command -v collab >/dev/null 2>&1 && ~/bin/collab hook pre-write || true",
	}
	for _, have := range kept {
		t.Run("good own path is kept and widened: "+have, func(t *testing.T) {
			t.Parallel()
			s := newSandbox(t)
			writeSettings(t, s.account(), preToolUse("Edit|Write", command(have)))

			s.mustOK(s.base("hooks", "install"))

			assert.Equal(t, []string{"Edit|Write|NotebookEdit " + have, worktreeEntry},
				commandsByMatcher(t, s.account(), "PreToolUse"))
		})
	}

	for _, have := range []string{
		"/usr/local/bin/notify;/opt/bin/collab hook stop",
		"/usr/local/bin/notify&&/opt/bin/collab hook stop",
		"notify\n/opt/bin/collab hook stop",
		"$(which x)/collab hook stop",
	} {
		t.Run("bad joined command stays untouched: "+have, func(t *testing.T) {
			t.Parallel()
			s := newSandbox(t)
			writeSettings(t, s.account(), `{"hooks":{"Stop":[{"hooks":[`+command(have)+`]}]}}`)

			s.mustOK(s.base("hooks", "install"))

			assert.Contains(t, commandsByMatcher(t, s.account(), "Stop"), " "+have)
		})
	}

	for _, have := range []string{"echo collab hook stop", "true # collab hook stop", "printf 'x; collab hook stop'"} {
		t.Run("bad mention does not count: "+have, func(t *testing.T) {
			t.Parallel()
			s := newSandbox(t)
			writeSettings(t, s.account(), `{"hooks":{"Stop":[{"hooks":[`+command(have)+`]}]}}`)

			r := s.mustOK(s.base("hooks", "install"))

			assert.Equal(t, []string{" " + have, " command -v collab >/dev/null 2>&1 && collab hook stop || true"},
				commandsByMatcher(t, s.account(), "Stop"))
			assert.Contains(t, r.err, "does not run it")
		})
	}

	t.Run("good dry run shows the old and new command", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		writeSettings(t, s.account(), preToolUse("Edit|Write|NotebookEdit", command("collab hook pre-write")))

		r := s.mustOK(s.base("hooks", "install", "--dry-run"))

		assert.Contains(t, r.out, "update PreToolUse: collab hook pre-write -> "+preWriteCmd)
	})

	broken := map[string]string{
		"bad invalid JSON":         `{"hooks":`,
		"bad not an object":        `[]`,
		"bad null":                 `null`,
		"bad hooks is a list":      `{"hooks":[]}`,
		"bad event is an object":   `{"hooks":{"Stop":{}}}`,
		"bad group hooks a string": `{"hooks":{"Stop":[{"hooks":"x"}]}}`,
	}
	for name, content := range broken {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSandbox(t)
			writeSettings(t, s.account(), content)

			r := s.base("hooks", "install")

			assert.Equal(t, cli.ExitError, r.code, r.out)
			assert.Contains(t, r.err, s.account())
			assert.Equal(t, content, readSettings(t, s.account()))
		})
	}

	t.Run("good symlinked settings file stays a link", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		target := filepath.Join(t.TempDir(), "real.json")
		writeSettings(t, target, `{"model":"m"}`)
		require.NoError(t, os.Symlink(target, s.account()))

		s.mustOK(s.base("hooks", "install"))

		info, err := os.Lstat(s.account())
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&fs.ModeSymlink)
		assert.Contains(t, readSettings(t, target), "collab hook pre-write")
	})
	t.Run("good local writes the main checkout", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		wt := s.start("t1", "pkg")
		local := filepath.Join(s.repo.Dir, ".claude", "settings.local.json")

		r := s.mustOK(s.cli(wt, "", "hooks", "install", "--local"))

		assert.Equal(t, local+"\n", r.out)
		assert.JSONEq(t, exampleFile(t, "claude-settings.json"), readSettings(t, local))
		assert.NoFileExists(t, s.account())
	})
	t.Run("good dry run changes nothing", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)

		r := s.mustOK(s.base("hooks", "install", "--dry-run"))

		assert.Contains(t, r.out, "would update "+s.account())
		assert.Contains(t, r.out, "add PreToolUse")
		assert.NoFileExists(t, s.account())
	})
}

func TestHooksInstallUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"hooks"},
		{"hooks", "remove"},
		{"hooks", "install", "extra"},
		{"hooks", "install", "--global"},
		{"hooks", "install", "--force"},
		{"hooks", "install", "--git", "--local"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			s := newSandbox(t)

			r := s.base(args...)

			assert.Equal(t, cli.ExitError, r.code, r.out)
			assert.NoFileExists(t, s.account())
			assert.NoFileExists(t, filepath.Join(s.repo.Dir, ".git", "hooks", "pre-commit"))
		})
	}
}

func assertExampleHooks(t *testing.T, dir string) {
	t.Helper()
	for _, name := range gitHookNames {
		path := filepath.Join(dir, name)
		assert.Equal(t, exampleFile(t, name), readSettings(t, path), name)
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.NotZero(t, info.Mode().Perm()&0o100, "%s is not executable", name)
	}
}

func writeHook(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, dirMode))
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), fileMode))
	require.NoError(t, os.Chmod(path, hookMode)) // #nosec G302 -- the hook must be executable
}

func TestHooksInstallGit(t *testing.T) {
	t.Parallel()

	t.Run("good installs into the common hooks directory, once", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		wt := s.start("t1", "pkg")
		dir := filepath.Join(s.repo.Dir, ".git", "hooks")

		s.mustOK(s.cli(wt, "", "hooks", "install", "--git"))
		assertExampleHooks(t, dir)
		r := s.mustOK(s.base("hooks", "install", "--git"))

		assert.Equal(t, 3, strings.Count(r.out, "unchanged "), r.out)
		assert.NoFileExists(t, s.account())
		assert.NoFileExists(t, s.gitconfig)
	})
	t.Run("good core.hooksPath relative to the checkout", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		s.repo.Run("config", "core.hooksPath", "githooks")
		sub := filepath.Join(s.repo.Dir, "pkg")

		s.mustOK(s.cli(sub, "", "hooks", "install", "--git"))

		assertExampleHooks(t, filepath.Join(s.repo.Dir, "githooks"))
	})
	t.Run("good bare layout", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		bare := filepath.Join(filepath.Dir(s.repo.Dir), "bare")
		s.gitIn(s.repo.Dir, "clone", "--bare", s.repo.Dir, bare)
		tree := filepath.Join(bare, "trees", "main")
		s.gitIn(bare, "worktree", "add", tree, "main")

		s.mustOK(s.cli(tree, "", "hooks", "install", "--git"))

		assertExampleHooks(t, filepath.Join(bare, "hooks"))
	})
	t.Run("bad foreign hook stops the whole install", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		dir := filepath.Join(s.repo.Dir, ".git", "hooks")
		writeHook(t, dir, "pre-merge-commit", foreignHook)

		for _, args := range [][]string{{"--git"}, {"--git", "--dry-run"}} {
			r := s.base(append([]string{"hooks", "install"}, args...)...)

			assert.Equal(t, cli.ExitError, r.code, r.out)
			assert.Contains(t, r.err, filepath.Join(dir, "pre-merge-commit"))
			assert.Contains(t, r.err, "collab check-commit --merge || exit $?")
			assert.Contains(t, r.err, "--force")
		}
		assert.Equal(t, foreignHook, readSettings(t, filepath.Join(dir, "pre-merge-commit")))
		assert.NoFileExists(t, filepath.Join(dir, "pre-commit"))
	})
	t.Run("good force replaces the link, not the linked file", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		dir := filepath.Join(s.repo.Dir, ".git", "hooks")
		shared := t.TempDir()
		writeHook(t, shared, "shared.sh", foreignHook)
		require.NoError(t, os.Symlink(filepath.Join(shared, "shared.sh"), filepath.Join(dir, "pre-commit")))

		s.mustOK(s.base("hooks", "install", "--git", "--force"))

		assertExampleHooks(t, dir)
		assert.Equal(t, foreignHook, readSettings(t, filepath.Join(shared, "shared.sh")))
	})
	t.Run("good chained hook is left alone", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		dir := filepath.Join(s.repo.Dir, ".git", "hooks")
		chained := foreignHook + "collab check-commit || exit $?\n"
		writeHook(t, dir, "pre-commit", chained)

		s.mustOK(s.base("hooks", "install", "--git", "--force"))

		assert.Equal(t, chained, readSettings(t, filepath.Join(dir, "pre-commit")))
	})
	foreign := []struct {
		name, hook, content, why string
	}{
		{"comment only", "pre-commit", "#!/bin/sh\n# collab check-commit\nlint\n", "only in a comment or text"},
		{"echo only", "post-commit", "#!/bin/sh\necho \"run collab radar\"\n", "only in a comment or text"},
		{"merge hook without --merge", "pre-merge-commit", "#!/bin/sh\nexec collab check-commit\n", "without --merge"},
	}
	for _, tt := range foreign {
		t.Run("bad "+tt.name+" is foreign", func(t *testing.T) {
			t.Parallel()
			s := newSandbox(t)
			dir := filepath.Join(s.repo.Dir, ".git", "hooks")
			writeHook(t, dir, tt.hook, tt.content)

			r := s.base("hooks", "install", "--git")

			assert.Equal(t, cli.ExitError, r.code, r.out)
			assert.Contains(t, r.err, tt.why)
			assert.Equal(t, tt.content, readSettings(t, filepath.Join(dir, tt.hook)))
		})
	}
	t.Run("good wrapped collab calls count", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		dir := filepath.Join(s.repo.Dir, ".git", "hooks")
		writeHook(t, dir, "pre-commit", "#!/bin/sh\nif ! /opt/bin/collab check-commit; then exit 1; fi\n")
		writeHook(t, dir, "pre-merge-commit", "#!/bin/sh\nexec env X=1 collab check-commit --merge\n")
		writeHook(t, dir, "post-commit", "#!/bin/sh\ntimeout 5 collab radar --quiet>/dev/null || true\n")

		r := s.mustOK(s.base("hooks", "install", "--git"))

		assert.Equal(t, 3, strings.Count(r.out, "unchanged "), r.out)
	})
	t.Run("good global uses a system core.hooksPath", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		system := filepath.Join(s.home, "system.conf")
		dir := filepath.Join(s.home, "system-hooks")
		writeSettings(t, system, "[core]\n\thooksPath = "+dir+"\n")
		env := s.git.(gitx.Exec).Env
		s.git = gitx.Exec{Env: append(slices.Clone(env), "GIT_CONFIG_SYSTEM="+system, "GIT_CONFIG_NOSYSTEM=0")}

		r := s.mustOK(s.base("hooks", "install", "--git", "--global"))

		assertExampleHooks(t, dir)
		assert.NoFileExists(t, s.gitconfig)
		assert.Contains(t, r.err, "system core.hooksPath")
	})
	t.Run("good own hook without the mode is made executable", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		dir := filepath.Join(s.repo.Dir, ".git", "hooks")
		writeSettings(t, filepath.Join(dir, "pre-commit"), exampleFile(t, "pre-commit"))

		s.mustOK(s.base("hooks", "install", "--git"))

		assertExampleHooks(t, dir)
	})
	t.Run("good dry run changes nothing", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)

		r := s.mustOK(s.base("hooks", "install", "--git", "--global", "--dry-run"))

		assert.Contains(t, r.out, "would write "+filepath.Join(s.home, ".config", "git", "hooks", "pre-commit"))
		assert.Contains(t, r.out, "would set git config --global core.hooksPath")
		assert.NoDirExists(t, filepath.Join(s.home, ".config"))
		assert.NoFileExists(t, s.gitconfig)
	})
	t.Run("good global install, once", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		dir := filepath.Join(s.home, ".config", "git", "hooks")

		r := s.mustOK(s.base("hooks", "install", "--git", "--global"))

		assertExampleHooks(t, dir)
		assert.Equal(t, dir, s.gitIn(s.repo.Dir, "config", "--global", "core.hooksPath"))
		assert.Contains(t, r.err, ".git/hooks")
		again := s.mustOK(s.base("hooks", "install", "--git", "--global"))
		assert.Equal(t, 3, strings.Count(again.out, "unchanged "), again.out)
	})
	t.Run("good global keeps an existing core.hooksPath", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		writeSettings(t, s.gitconfig, "[core]\n\thooksPath = ~/mine\n")

		r := s.mustOK(s.base("hooks", "install", "--git", "--global"))

		assertExampleHooks(t, filepath.Join(s.home, "mine"))
		assert.Equal(t, "~/mine", s.gitIn(s.repo.Dir, "config", "--global", "core.hooksPath"))
		assert.Contains(t, r.err, "already")
	})
	t.Run("bad global relative core.hooksPath", func(t *testing.T) {
		t.Parallel()
		s := newSandbox(t)
		writeSettings(t, s.gitconfig, "[core]\n\thooksPath = .githooks\n")

		r := s.base("hooks", "install", "--git", "--global")

		assert.Equal(t, cli.ExitError, r.code, r.out)
		assert.Contains(t, r.err, "relative")
		assert.NoDirExists(t, filepath.Join(s.repo.Dir, ".githooks"))
	})
}
