package offload_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/offload"
)

const switcher = `accounts:
  alpha:
    paths: [~/src/alpha]
    exclude:
      skills: ["x*"]
  beta:
    dir: ~/b  dir
    paths: [~/src/beta, ~/missing]
  free:
    env: {K: v}
`

type env struct {
	vars map[string]string
	home string
}

// newEnv makes a home with the repositories src/alpha/repo, src/beta/repo and src/other.
func newEnv(t *testing.T) env {
	t.Helper()
	home := t.TempDir()
	for _, dir := range []string{"src/alpha/repo", "src/beta/repo", "src/other"} {
		require.NoError(t, os.MkdirAll(filepath.Join(home, dir), 0o700))
	}
	return env{home: home, vars: map[string]string{"HOME": home}}
}

func (e env) getenv(name string) string { return e.vars[name] }

func (e env) path(rel string) string { return filepath.Join(e.home, rel) }

func (e env) write(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func (e env) switcherPath() string { return e.path(".config/claude-switcher/config.yaml") }

func (e env) dirs() map[string]string {
	return map[string]string{
		"default": e.path(".claude"), "alpha": e.path(".claude-alpha"),
		"beta": e.path("b  dir"), "free": e.path(".claude-free"),
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	all := []string{"default", "alpha", "beta", "free"}
	tests := []struct {
		name       string
		switcher   string
		list       string // "" writes no file
		repo       string
		allowed    []string
		noSwitcher bool
	}{
		{name: "no files", repo: "src/other", allowed: all, noSwitcher: true},
		{name: "confined accounts stay home", repo: "src/other", allowed: []string{"default", "free"}},
		{name: "own directory", repo: "src/alpha/repo", allowed: []string{"default", "alpha", "free"}},
		{name: "second path of an account", repo: "src/beta/repo", allowed: []string{"default", "beta", "free"}},
		{name: "unconfined", repo: "src/other", list: "unconfined: [alpha]\n", allowed: []string{"default", "alpha", "free"}},
		{name: "rule of a parent", repo: "src/alpha/repo", list: "rules:\n- path: ~/src\n  accounts: [alpha]\n", allowed: []string{"alpha"}},
		{name: "rule cannot lift a ban", repo: "src/other", list: "rules:\n- path: \"~\"\n  accounts: [default, alpha]\n", allowed: []string{"default"}},
		{
			name: "deepest rule wins", repo: "src/alpha/repo",
			list:    "rules:\n- path: ~/src/alpha\n  accounts: [free]\n- path: ~/src\n  accounts: [default]\n",
			allowed: []string{"free"},
		},
		{name: "rule of another tree", repo: "src/other", list: "rules:\n- path: ~/src/beta\n  accounts: []\n", allowed: []string{"default", "free"}},
		{name: "none allowed", repo: "src/other", list: "rules:\n- path: ~/src\n  accounts: []\n"},
		{name: "default needs no switcher", repo: "src/other", list: "rules:\n- path: ~/src\n  accounts: [default]\n", allowed: []string{"default"}, noSwitcher: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			if !tt.noSwitcher {
				e.write(t, e.switcherPath(), switcher)
			}
			if tt.list != "" {
				e.write(t, offload.Path(e.home), tt.list)
			}
			list, err := offload.Load(e.getenv, e.path(tt.repo))
			require.NoError(t, err)
			var want, dirs []string
			for _, name := range all {
				dirs = append(dirs, e.dirs()[name])
			}
			for _, name := range tt.allowed {
				want = append(want, e.dirs()[name])
			}
			assert.ElementsMatch(t, want, list.Filter(dirs))
		})
	}
}

func TestLoadFailsClosed(t *testing.T) {
	t.Parallel()
	const good = "rules:\n- path: ~/src\n  accounts: [alpha]\n"
	tests := []struct{ name, switcher, list string }{
		{name: "empty list", list: "\n"},
		{name: "comment only", list: "# rules\n"},
		{name: "bad yaml", list: "rules: [\n"},
		{name: "unknown key", list: "rules:\n- path: ~/src\n  acounts: [alpha]\n"},
		{name: "second document", list: good + "---\nrules: []\n"},
		{name: "no accounts", list: "rules:\n- path: ~/src\n"},
		{name: "relative path", list: "rules:\n- path: src\n  accounts: [alpha]\n"},
		{name: "bare tilde is null", list: "rules:\n- path: ~\n  accounts: [alpha]\n"},
		{name: "second rule for a path", list: good + "- path: ~/src/\n  accounts: [default]\n"},
		{name: "unknown name", list: "rules:\n- path: ~/src\n  accounts: [default, nobody]\n"},
		{name: "unknown unconfined name", list: "unconfined: [nobody]\n"},
		{name: "bad switcher config", switcher: "accounts: [\n"},
		{name: "blank switcher config", switcher: "\n"},
		{name: "comment only switcher config", switcher: "# accounts\n"},
		{name: "renamed switcher key", switcher: "accounts:\n  alpha:\n    folders: [~/src]\n"},
		{name: "relative switcher path", switcher: "accounts:\n  alpha:\n    paths: [src]\n"},
		{name: "relative switcher dir", switcher: "accounts:\n  alpha:\n    dir: x\n    paths: [~/nowhere]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			if tt.switcher == "" {
				tt.switcher = switcher
			}
			e.write(t, e.switcherPath(), tt.switcher)
			if tt.list != "" {
				e.write(t, offload.Path(e.home), tt.list)
			}
			_, err := offload.Load(e.getenv, e.path("src/other"))
			assert.ErrorIs(t, err, offload.ErrList)
		})
	}
}

func TestLoadUnreadable(t *testing.T) {
	t.Parallel()
	t.Run("dangling link", func(t *testing.T) {
		for _, path := range []func(env) string{env.switcherPath, func(e env) string { return offload.Path(e.home) }} {
			e := newEnv(t)
			require.NoError(t, os.MkdirAll(filepath.Dir(path(e)), 0o700))
			require.NoError(t, os.Symlink(e.path("gone"), path(e)))
			_, err := offload.Load(e.getenv, e.path("src/other"))
			assert.ErrorIs(t, err, offload.ErrList)
		}
	})
	t.Run("relative home", func(t *testing.T) {
		_, err := offload.Load(func(string) string { return "" }, t.TempDir())
		assert.ErrorIs(t, err, offload.ErrList)
	})
	t.Run("missing repository", func(t *testing.T) {
		e := newEnv(t)
		_, err := offload.Load(e.getenv, e.path("gone"))
		assert.ErrorIs(t, err, offload.ErrList)
	})
}

func TestLoadSwitcherConfigOverride(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.vars["CLAUDE_SWITCHER_CONFIG"] = e.path("elsewhere.yaml")
	e.write(t, e.path("elsewhere.yaml"), switcher)
	list, err := offload.Load(e.getenv, e.path("src/other"))
	require.NoError(t, err)
	assert.False(t, list.Allows(e.dirs()["alpha"]))
}

func TestLoadMissingSwitcherOverride(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.vars["CLAUDE_SWITCHER_CONFIG"] = e.path("gone.yaml")
	_, err := offload.Load(e.getenv, e.path("src/other"))
	assert.ErrorIs(t, err, offload.ErrList)
}

// A restricted list cannot tell which account an unknown directory is.
func TestRestrictedListRefusesAnUnknownAccount(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.write(t, e.switcherPath(), switcher)
	list, err := offload.Load(e.getenv, e.path("src/other"))
	require.NoError(t, err)
	for _, dir := range []string{"", "relative"} {
		assert.False(t, list.Allows(dir), "%q", dir)
	}
	assert.True(t, offload.List{}.Allows(""))
}

// A restriction must hold for every spelling of a directory.
func TestOtherSpelling(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.write(t, e.switcherPath(), switcher)
	e.write(t, offload.Path(e.home), "rules:\n- path: ~/src/beta\n  accounts: []\n")
	require.NoError(t, os.Symlink(e.path("src/beta/repo"), e.path("link")))
	spellings := []string{e.path("link")}
	upper := filepath.Join(e.home, strings.ToUpper("src"), "beta", "repo")
	if _, err := os.Stat(upper); err == nil { // a file system that ignores letter case
		spellings = append(spellings, upper)
	}
	for _, repo := range spellings {
		list, err := offload.Load(e.getenv, repo)
		require.NoError(t, err)
		assert.False(t, list.Allows(e.dirs()["default"]), repo)
	}

	require.NoError(t, os.MkdirAll(e.dirs()["alpha"], 0o700))
	require.NoError(t, os.Symlink(e.dirs()["alpha"], e.path("alias")))
	list, err := offload.Load(e.getenv, e.path("src/other"))
	require.NoError(t, err)
	assert.False(t, list.Allows(e.path("alias")+"/"), "a link to a banned account")
}

func TestZeroList(t *testing.T) {
	t.Parallel()
	all := []string{"/a", "/b"}
	assert.Equal(t, all, offload.List{}.Filter(all))
}
