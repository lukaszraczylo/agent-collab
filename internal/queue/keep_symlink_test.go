package queue_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestLandKeepCarriesSymlinkWithoutFollowingIt(t *testing.T) {
	t.Parallel()
	const secret = "outside data\n"
	e := newEnv(t, "base: main\nkeep:\n  - notes\n", map[string]string{".gitignore": "notes\n"})
	e.addTask("a", map[string]string{"a.txt": "a\n"})
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.txt"), []byte(secret), fileMode))
	require.NoError(t, os.Symlink(outside, filepath.Join(e.worktreePath("a"), "notes")))

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State)
	kept := filepath.Join(e.common, "collab", "kept", "a", "notes")
	info, err := os.Lstat(kept)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "the link itself must be kept")
	target, err := os.Readlink(kept)
	require.NoError(t, err)
	assert.Equal(t, outside, target)
	got, err := os.ReadFile(filepath.Join(outside, "secret.txt")) // #nosec G304 -- test temp dir
	require.NoError(t, err)
	assert.Equal(t, secret, string(got), "the link target must stay untouched")
	assert.NoDirExists(t, e.worktreePath("a"))
}
