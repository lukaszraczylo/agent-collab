package keep

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMoveThatFailsAtOnceLeavesNoDirectory(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "kept")

	dir, err := Move(root, "a", t.TempDir(), []string{"sub/missing"})

	require.Error(t, err)
	assert.Empty(t, dir)
	assert.NoDirExists(t, filepath.Join(root, "a"))
}

func TestMoveReportsTheDirectoryAfterAPartialMove(t *testing.T) {
	t.Parallel()
	root, wt := filepath.Join(t.TempDir(), "kept"), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(wt, "f"), []byte("x\n"), 0o600))

	dir, err := Move(root, "a", wt, []string{"f", "missing"})

	require.Error(t, err)
	assert.Equal(t, filepath.Join(root, "a"), dir)
	assert.FileExists(t, filepath.Join(dir, "f"))
}
