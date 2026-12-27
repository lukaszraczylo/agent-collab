package spawn_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/offload"
	"github.com/lukaszraczylo/agent-collab/internal/spawn"
)

type fakeRunner struct {
	err   error
	calls [][]string
}

func (f *fakeRunner) Output(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	return "", f.err
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLaunchArgv(t *testing.T) {
	argv := []string{"env", "A=b c", "claude", "--", "Run: x"}
	tests := []struct {
		name string
		env  map[string]string
		want []string
	}{
		{
			"rex", map[string]string{"REX_BLOCK": "block:1-a"},
			[]string{"rex", "split", "-b", "block:1-a", "--split=right", "--focus=false", "--cwd", "/repo", "--"},
		},
		{"tmux", map[string]string{"TMUX": "/tmp/t,1,0"}, []string{"tmux", "split-window", "-d", "-h", "-c", "/repo", "--"}},
		{
			"tmux inside rex", map[string]string{"TMUX": "/tmp/t,1,0", "REX_BLOCK": "block:1-a"},
			[]string{"tmux", "split-window", "-d", "-h", "-c", "/repo", "--"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeRunner{}
			l, err := spawn.Terminal(env(tt.env), f)
			require.NoError(t, err)
			require.NoError(t, l.Launch(context.Background(), "/repo", argv))
			require.Len(t, f.calls, 1)
			assert.Equal(t, append(slices.Clone(tt.want), argv...), f.calls[0])
		})
	}
}

func TestTerminalRefuses(t *testing.T) {
	for name, m := range map[string]map[string]string{
		"neither":   {},
		"bad block": {"REX_BLOCK": "--focus"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := spawn.Terminal(env(m), &fakeRunner{})
			require.ErrorIs(t, err, spawn.ErrNoTerminal)
		})
	}
	_, err := spawn.Terminal(env(map[string]string{"TMUX": "x"}), nil)
	require.ErrorIs(t, err, spawn.ErrNoTerminal)
}

func TestLaunchReportsFailure(t *testing.T) {
	boom := errors.New("boom")
	l, err := spawn.Terminal(env(map[string]string{"TMUX": "x"}), &fakeRunner{err: boom})
	require.NoError(t, err)
	require.ErrorIs(t, l.Launch(context.Background(), "/repo", []string{"claude"}), boom)
}

func TestCommand(t *testing.T) {
	argv, err := spawn.Command(spawn.Session{
		ConfigDir: "/home/u/.claude-work", Home: "/home/u", Token: "0123abcd",
		Flags: []string{"--add-dir", "/a"}, Prompt: "Run: collab handoff accept x",
	})
	require.NoError(t, err)
	assert.Equal(t, "env", argv[0])
	for _, name := range []string{
		"CLAUDECODE", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CODE_SESSION_ID",
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
	} {
		i := slices.Index(argv, name)
		require.Positive(t, i, name)
		assert.Equal(t, "-u", argv[i-1], name)
	}
	assert.Equal(t, []string{
		"CLAUDE_CONFIG_DIR=/home/u/.claude-work", "COLLAB_SPAWN=0123abcd", "CLAUDE_SWITCHER_DISABLE=1",
		"claude", "--add-dir", "/a", "--", "Run: collab handoff accept x",
	}, argv[len(argv)-8:])

	argv, err = spawn.Command(spawn.Session{ConfigDir: "/home/u/.claude", Home: "/home/u", Token: "0123abcd"})
	require.NoError(t, err)
	i := slices.Index(argv, "CLAUDE_CONFIG_DIR")
	require.Positive(t, i)
	assert.Equal(t, "-u", argv[i-1])
	assert.Equal(t, "claude", argv[len(argv)-1], "no prompt means no separator")

	for _, dir := range []string{"", "relative", "/a\nb"} {
		_, err := spawn.Command(spawn.Session{ConfigDir: dir, Home: "/home/u", Token: "0123abcd"})
		require.Error(t, err, "%q", dir)
	}
}

func TestCommandRefusesAccountOffTheList(t *testing.T) {
	home := t.TempDir()
	path := offload.Path(home)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("rules:\n- path: \"~\"\n  accounts: [default]\n"), 0o600))
	list, err := offload.Load(func(name string) string {
		if name == "HOME" {
			return home
		}
		return ""
	}, home)
	require.NoError(t, err)

	session := spawn.Session{Home: home, ConfigDir: filepath.Join(home, ".claude-work"), Allowed: list}
	_, err = spawn.Command(session)
	require.ErrorIs(t, err, offload.ErrNotAllowed)

	session.ConfigDir = filepath.Join(home, ".claude")
	_, err = spawn.Command(session)
	require.NoError(t, err)
}
