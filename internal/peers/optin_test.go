package peers_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
)

// isolatedRepo keeps the developer's global config out of the test.
func isolatedRepo(t *testing.T, entries ...string) (gitx.Runner, string) {
	t.Helper()
	git := gitx.Exec{Env: []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}}
	dir := t.TempDir()
	_, err := git.Run(t.Context(), dir, "init", "-q")
	require.NoError(t, err)
	for _, entry := range entries {
		_, err = git.Run(t.Context(), dir, "config", "--add", "collab.peers", entry)
		require.NoError(t, err)
	}
	return git, dir
}

func TestOptedIn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		configDir string
		entries   []string
		want      bool
	}{
		"unset":                 {configDir: "/h/.claude"},
		"listed":                {configDir: "/h/.claude", entries: []string{"/h/.claude"}, want: true},
		"listed with slash":     {configDir: "/h/.claude", entries: []string{"/h/.claude/"}, want: true},
		"unclean config dir":    {configDir: "/h//.claude/", entries: []string{"/h/.claude"}, want: true},
		"other dir listed":      {configDir: "/h/.claude", entries: []string{"/h/.claude-other"}},
		"first of two entries":  {configDir: "/h/a", entries: []string{"/h/a", "/h/b"}, want: true},
		"second of two entries": {configDir: "/h/b", entries: []string{"/h/a", "/h/b"}, want: true},
		"empty entry and cwd":   {configDir: ".", entries: []string{""}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			git, dir := isolatedRepo(t, tc.entries...)
			got, err := peers.OptedIn(t.Context(), git, dir, tc.configDir)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

type failingGit struct{ err error }

func (f failingGit) Run(context.Context, string, ...string) (string, error) { return "", f.err }

func TestOptedInReportsGitFailure(t *testing.T) {
	t.Parallel()
	for name, cause := range map[string]error{
		"bad config":  &gitx.Error{Code: 128},
		"git missing": errors.New("exec: git not found"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := peers.OptedIn(t.Context(), failingGit{cause}, t.TempDir(), "/h/.claude")
			require.ErrorIs(t, err, cause)
			assert.False(t, got)
		})
	}
}

func TestConfigDirDefault(t *testing.T) {
	t.Parallel()
	env := func(vars map[string]string) func(string) string {
		return func(k string) string { return vars[k] }
	}
	assert.Equal(t, "/h/.claude", peers.ConfigDir(env(map[string]string{"HOME": "/h"})))
	assert.Equal(t, "/x/.claude-a", peers.ConfigDir(env(map[string]string{"HOME": "/h", "CLAUDE_CONFIG_DIR": "/x/.claude-a/"})))
}

func TestHandoffOptedIn(t *testing.T) {
	t.Parallel()
	git, dir := isolatedRepo(t, "/h/.claude")
	got, err := peers.HandoffOptedIn(t.Context(), git, dir, "/h/.claude")
	require.NoError(t, err)
	assert.False(t, got, "collab.peers alone does not opt in to handoff")

	_, err = git.Run(t.Context(), dir, "config", "--add", "collab.handoff", "/h/.claude/")
	require.NoError(t, err)
	got, err = peers.HandoffOptedIn(t.Context(), git, dir, "/h/.claude")
	require.NoError(t, err)
	assert.True(t, got)

	cause := errors.New("exec: git not found")
	got, err = peers.HandoffOptedIn(t.Context(), failingGit{cause}, dir, "/h/.claude")
	require.ErrorIs(t, err, cause)
	assert.False(t, got)
}
