package cli_test

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

const (
	wantEntry    = `{"type":"command","command":"collab statusline","refreshInterval":5}`
	foreignEntry = `{"type":"command","command":"other-line"}`
)

type installTarget struct {
	name string
	// path prepares the harness and returns the file that the command changes.
	path func(h *harness) string
	args []string
}

func installTargets() []installTarget {
	return []installTarget{
		{
			name: "repository",
			args: []string{"statusline", "install"},
			path: func(h *harness) string {
				return filepath.Join(h.repo.Dir, ".claude", "settings.local.json")
			},
		},
		{
			name: "global",
			args: []string{"statusline", "install", "--global"},
			path: func(h *harness) string {
				dir := h.t.TempDir()
				h.env["CLAUDE_CONFIG_DIR"] = dir
				return filepath.Join(dir, "settings.json")
			},
		},
	}
}

func writeSettings(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), dirMode))
	require.NoError(t, os.WriteFile(path, []byte(content), fileMode))
}

func readSettings(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- test path under a temp directory
	require.NoError(t, err)
	return string(data)
}

func statusLineOf(t *testing.T, path string) string {
	t.Helper()
	var settings map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(readSettings(t, path)), &settings))
	return string(settings["statusLine"])
}

func TestStatuslineInstall(t *testing.T) {
	t.Parallel()
	for _, target := range installTargets() {
		t.Run(target.name, func(t *testing.T) {
			t.Parallel()
			t.Run("missing file", func(t *testing.T) {
				t.Parallel()
				h := newCollab(t)
				path := target.path(h)
				r := h.mustOK(h.base(target.args...))
				assert.Equal(t, path+"\n", r.out)
				assert.JSONEq(t, wantEntry, statusLineOf(t, path))
			})
			t.Run("keeps other keys and the file mode", func(t *testing.T) {
				t.Parallel()
				h := newCollab(t)
				path := target.path(h)
				writeSettings(t, path, `{"model":"m","big":12345678901234567890,"env":{"A":"<&>"}}`)
				require.NoError(t, os.Chmod(path, 0o640)) // #nosec G302 -- the test needs a mode that differs from the default
				h.mustOK(h.base(target.args...))
				got := readSettings(t, path)
				assert.Contains(t, got, "12345678901234567890")
				assert.Contains(t, got, `"<&>"`)
				assert.Contains(t, got, `"model": "m"`)
				assert.JSONEq(t, wantEntry, statusLineOf(t, path))
				info, err := os.Stat(path)
				require.NoError(t, err)
				assert.Equal(t, fs.FileMode(0o640), info.Mode().Perm())
				entries, err := os.ReadDir(filepath.Dir(path))
				require.NoError(t, err)
				assert.Len(t, entries, 1, "no temp file stays")
			})
			t.Run("second run changes nothing", func(t *testing.T) {
				t.Parallel()
				h := newCollab(t)
				path := target.path(h)
				h.mustOK(h.base(target.args...))
				before := readSettings(t, path)
				r := h.mustOK(h.base(target.args...))
				assert.Equal(t, "unchanged "+path+"\n", r.out)
				assert.Equal(t, before, readSettings(t, path))
			})
			t.Run("own command with other fields stays", func(t *testing.T) {
				t.Parallel()
				h := newCollab(t)
				path := target.path(h)
				content := `{"statusLine":{"type":"command","command":"collab statusline","padding":1}}`
				writeSettings(t, path, content)
				h.mustOK(h.base(target.args...))
				assert.Equal(t, content, readSettings(t, path))
				h.mustOK(h.base(append(target.args, "--force")...))
				assert.JSONEq(t, wantEntry, statusLineOf(t, path))
			})
			t.Run("foreign status line", func(t *testing.T) {
				t.Parallel()
				h := newCollab(t)
				path := target.path(h)
				content := `{"statusLine":` + foreignEntry + `}`
				writeSettings(t, path, content)
				r := h.base(target.args...)
				assert.Equal(t, cli.ExitError, r.code)
				assert.Contains(t, r.err, "--force")
				assert.Empty(t, r.out)
				assert.Equal(t, content, readSettings(t, path))
				h.mustOK(h.base(append(target.args, "--force")...))
				assert.JSONEq(t, wantEntry, statusLineOf(t, path))
			})
			for name, content := range map[string]string{"bad json": "{", "empty": "", "array": "[]", "null": "null"} {
				t.Run("refuses "+name, func(t *testing.T) {
					t.Parallel()
					h := newCollab(t)
					path := target.path(h)
					writeSettings(t, path, content)
					r := h.base(append(target.args, "--force")...)
					assert.Equal(t, cli.ExitError, r.code)
					assert.Contains(t, r.err, path)
					assert.Equal(t, content, readSettings(t, path))
				})
			}
			t.Run("follows a symlink and keeps it", func(t *testing.T) {
				t.Parallel()
				h := newCollab(t)
				path := target.path(h)
				real := filepath.Join(t.TempDir(), "real.json")
				writeSettings(t, real, `{"model":"m"}`)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), dirMode))
				require.NoError(t, os.Symlink(real, path))
				h.mustOK(h.base(target.args...))
				link, err := os.Readlink(path)
				require.NoError(t, err)
				assert.Equal(t, real, link)
				assert.JSONEq(t, wantEntry, statusLineOf(t, real))
			})
			t.Run("follows a relative dangling symlink", func(t *testing.T) {
				t.Parallel()
				h := newCollab(t)
				path := target.path(h)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), dirMode))
				require.NoError(t, os.Symlink("real.json", path))
				h.mustOK(h.base(target.args...))
				link, err := os.Readlink(path)
				require.NoError(t, err)
				assert.Equal(t, "real.json", link)
				assert.JSONEq(t, wantEntry, statusLineOf(t, filepath.Join(filepath.Dir(path), "real.json")))
			})
			t.Run("refuses a symlink loop", func(t *testing.T) {
				t.Parallel()
				h := newCollab(t)
				path := target.path(h)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), dirMode))
				require.NoError(t, os.Symlink(filepath.Base(path), path))
				r := h.base(target.args...)
				assert.Equal(t, cli.ExitError, r.code, r.out)
			})
		})
	}
}

func TestStatuslineInstallLocations(t *testing.T) {
	t.Parallel()
	t.Run("a linked worktree installs in the main checkout", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		wt := filepath.Join(t.TempDir(), "wt")
		h.repo.Run("worktree", "add", "-b", "side", wt)
		r := h.mustOK(h.cli(wt, "", "statusline", "install"))
		assert.Equal(t, filepath.Join(h.repo.Dir, ".claude", "settings.local.json")+"\n", r.out)
		assert.NoDirExists(t, filepath.Join(wt, ".claude"))
	})
	t.Run("global uses HOME without CLAUDE_CONFIG_DIR and needs no repository", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		h.env["HOME"] = t.TempDir()
		r := h.mustOK(h.cli(t.TempDir(), "", "statusline", "install", "--global"))
		assert.Equal(t, filepath.Join(h.env["HOME"], ".claude", "settings.json")+"\n", r.out)
	})
}

func TestStatuslineInstallErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		env    map[string]string
		name   string
		errHas string
		args   []string
	}{
		{name: "outside a repository", args: []string{"install"}, errHas: "repository"},
		{
			name: "global without a config dir", args: []string{"install", "--global"}, errHas: "absolute",
			env: map[string]string{"HOME": ""},
		},
		{
			name: "relative config dir", args: []string{"install", "--global"}, errHas: "absolute",
			env: map[string]string{"CLAUDE_CONFIG_DIR": "rel"},
		},
		{name: "extra argument", args: []string{"install", "x"}, errHas: "no argument"},
		{name: "unknown flag", args: []string{"install", "--nope"}, errHas: "nope"},
		{name: "unknown subcommand", args: []string{"remove"}, errHas: "install"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newCollab(t)
			maps.Copy(h.env, tc.env)
			r := h.cli(t.TempDir(), "", append([]string{"statusline"}, tc.args...)...)
			assert.Equal(t, cli.ExitError, r.code, r.out)
			assert.Contains(t, r.err, tc.errHas)
		})
	}
	t.Run("bare repository", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		bare := filepath.Join(t.TempDir(), "bare.git")
		h.repo.Run("clone", "--bare", h.repo.Dir, bare)
		r := h.cli(bare, "", "statusline", "install")
		assert.Equal(t, cli.ExitError, r.code, r.out)
		assert.Contains(t, r.err, "--global")
	})
}
