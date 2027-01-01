package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

const listRefusal = "cannot apply the offload list"

// homeFile writes a file under the home directory of the harness.
func (h *harness) homeFile(rel, content string) {
	h.t.Helper()
	path := filepath.Join(h.env["HOME"], rel)
	require.NoError(h.t, os.MkdirAll(filepath.Dir(path), dirMode))
	require.NoError(h.t, os.WriteFile(path, []byte(content), fileMode))
}

// ban confines the accounts of the sessions to a directory that holds no repository.
func (h *harness) ban(banned ...session) {
	h.t.Helper()
	var b strings.Builder
	b.WriteString("accounts:\n")
	for _, s := range banned {
		fmt.Fprintf(&b, "  %s:\n    dir: %s\n    paths: [/nonexistent-elsewhere]\n", s.id, s.config)
	}
	h.homeFile(".config/claude-switcher/config.yaml", b.String())
}

func (h *harness) breakList() {
	h.t.Helper()
	h.homeFile(".config/collab/offload.yaml", "rulez: []\n")
}

func (h *harness) noOffer(id string) {
	h.t.Helper()
	assert.NoFileExists(h.t, filepath.Join(h.repo.Dir, ".git", "collab", "offers", id+".json"))
}

func TestOffloadSkipsABannedReceiver(t *testing.T) {
	t.Parallel()
	h, a, b, c := handoffSessions(t)
	h.ban(b)

	r := h.mustOK(a.offer("one"))

	assert.Contains(t, r.out, "uds:"+c.socket)
	assert.NotContains(t, r.out, b.socket)
}

func TestOffloadKeepsTheOfferOfAHiddenReceiver(t *testing.T) {
	t.Parallel()
	h, a, b, _ := handoffSessions(t)
	h.mustOK(a.offer("one"))
	h.ban(b)

	h.mustOK(a.offer("two"))

	assert.Contains(t, h.readFile(".git/collab/offers/one.json"), `"state":"offered"`)
}

func TestOffloadRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		setup func(h *harness, a, b, c session)
		name  string
		want  string
	}{
		{name: "broken list", setup: func(h *harness, _, _, _ session) { h.breakList() }, want: listRefusal},
		{name: "banned sender", setup: func(h *harness, a, _, _ session) { h.ban(a) }, want: "not allowed"},
		{name: "every peer banned", setup: func(h *harness, _, b, c session) { h.ban(b, c) }, want: "no peer can take a handoff"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, a, b, c := handoffSessions(t)
			tt.setup(h, a, b, c)

			r := a.offer("one")

			assert.Equal(t, cli.ExitError, r.code)
			assert.Contains(t, r.err, tt.want)
			h.noOffer("one")
		})
	}
}

func TestOffloadAcceptRefusesABannedAccount(t *testing.T) {
	t.Parallel()
	h, a, b, _ := handoffSessions(t)
	h.mustOK(a.offer("one"))
	h.ban(b)

	r := b.run("", "handoff", "accept", "one")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "not allowed")
	assert.NotContains(t, r.out+r.err, "xylophone")
	// A decline only gives work back.
	h.mustOK(b.run("", "handoff", "decline", "one"))
}

func TestOffloadHidesPeersFromListings(t *testing.T) {
	t.Parallel()
	h, a, b, c := handoffSessions(t)
	h.ban(b)

	r := h.mustOK(a.run("", "peers"))
	assert.NotContains(t, r.out, "claude-two-bbbb")
	assert.Contains(t, r.out, "claude-three-cccc")

	context := a.start()
	assert.NotContains(t, context, b.socket)
	assert.Contains(t, context, c.socket)

	banned := b.run("", "peers")
	assert.Contains(t, banned.out, "no sessions")
}

func TestOffloadBrokenListShowsNoPeers(t *testing.T) {
	t.Parallel()
	h, a, b, _ := handoffSessions(t)
	h.breakList()

	r := a.run("", "peers")
	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, listRefusal)
	assert.Empty(t, r.out)

	hook := a.hook("session-start")
	assert.NotContains(t, hook.out, b.socket)
	assert.Contains(t, hook.err, listRefusal)
}

func TestOffloadSpawnRefusesABannedAccount(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)
	h.ban(b)

	r := a.run("", "spawn", b.config)

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "not allowed")
	assert.Empty(t, f.launches)
}

func TestOffloadHandoffNeverSpawnsABannedAccount(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)
	h.ban(b)

	r := h.mustOK(a.offer("one"))

	require.Len(t, f.launches, 1)
	assert.Contains(t, f.launches[0], "CLAUDE_CONFIG_DIR="+a.config)
	assert.NotContains(t, f.launches[0], "CLAUDE_CONFIG_DIR="+b.config, r.out)
}

// The environment of a command cannot replace the account that the session recorded.
func TestOffloadIgnoresAnotherConfigDirOfABannedSession(t *testing.T) {
	t.Parallel()
	t.Run("accept", func(t *testing.T) {
		h, a, b, c := handoffSessions(t)
		h.mustOK(a.offer("one"))
		h.ban(b)
		b.config = c.config

		r := b.run("", "handoff", "accept", "one")

		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "not allowed")
		assert.NotContains(t, r.out+r.err, "xylophone")
	})
	t.Run("offer", func(t *testing.T) {
		h, a, _, c := handoffSessions(t)
		h.ban(a)
		a.config = c.config

		r := a.offer("one")

		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "not allowed")
		h.noOffer("one")
	})
	t.Run("spawn", func(t *testing.T) {
		h, f, a, b := spawnSetup(t)
		h.ban(a)
		banned := a.config
		a.config = b.config

		r := a.run("", "spawn", b.config)

		assert.Equal(t, cli.ExitError, r.code, banned)
		assert.Contains(t, r.err, "not allowed")
		assert.Empty(t, f.launches)
	})
}
