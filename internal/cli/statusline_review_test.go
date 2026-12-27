package cli_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

func TestStatuslineInstallKeepsAForeignLineOfAnotherFile(t *testing.T) {
	t.Parallel()
	tests := map[string]func(h *harness) string{
		"project": func(h *harness) string { return filepath.Join(h.repo.Dir, ".claude", "settings.json") },
		"account": func(h *harness) string {
			dir := h.t.TempDir()
			h.env["CLAUDE_CONFIG_DIR"] = dir
			return filepath.Join(dir, "settings.json")
		},
	}
	for name, other := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newCollab(t)
			path := other(h)
			writeSettings(t, path, `{"statusLine":`+foreignEntry+`}`)
			local := filepath.Join(h.repo.Dir, ".claude", "settings.local.json")

			r := h.base("statusline", "install")

			assert.Equal(t, cli.ExitError, r.code, r.out)
			assert.Contains(t, r.err, path)
			assert.NoFileExists(t, local)
			h.mustOK(h.base("statusline", "install", "--force"))
			assert.JSONEq(t, wantEntry, statusLineOf(t, local))
			assert.JSONEq(t, foreignEntry, statusLineOf(t, path))
		})
	}
}

func TestStatuslineInstallFollowsALinkThroughALinkedDirectory(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	root := t.TempDir()
	cfg, other := filepath.Join(root, "cfg"), filepath.Join(root, "other")
	require.NoError(t, os.MkdirAll(cfg, dirMode))
	require.NoError(t, os.MkdirAll(filepath.Join(other, "sub"), dirMode))
	writeSettings(t, filepath.Join(other, "real.json"), `{}`)
	writeSettings(t, filepath.Join(cfg, "real.json"), `{"unrelated":true}`)
	require.NoError(t, os.Symlink(filepath.Join(other, "sub"), filepath.Join(cfg, "d")))
	require.NoError(t, os.Symlink("d/../real.json", filepath.Join(cfg, "settings.json")))
	h.env["CLAUDE_CONFIG_DIR"] = cfg

	h.mustOK(h.base("statusline", "install", "--global"))

	assert.JSONEq(t, `{"unrelated":true}`, readSettings(t, filepath.Join(cfg, "real.json")))
	assert.JSONEq(t, wantEntry, statusLineOf(t, filepath.Join(other, "real.json")))
}

func TestStatuslineDoesNotCountAnExpiredOffer(t *testing.T) {
	t.Parallel()
	h, a, _, _ := handoffSessions(t)
	h.mustOK(a.offer("off"))
	h.clock.n.Add(int64((10 * time.Minute) / time.Second))

	assert.NotContains(t, h.statusline(300), "offer")
}
