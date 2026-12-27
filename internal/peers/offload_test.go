package peers_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/offload"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
)

func TestVisible(t *testing.T) {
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

	in := peers.Peer{Label: "in", Account: filepath.Join(home, ".claude")}
	out := peers.Peer{Label: "out", Account: filepath.Join(home, ".claude-x")}
	others := []peers.Peer{in, out}

	assert.Equal(t, []peers.Peer{in}, peers.Visible(in, others, list))
	assert.Empty(t, peers.Visible(out, others, list))
	assert.Equal(t, []peers.Peer{in, out}, others, "Visible must not change its argument")
}
