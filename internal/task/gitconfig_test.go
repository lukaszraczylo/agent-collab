package task_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAbandonKeepsFilesWithHiddenUntrackedFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t, keepConfig)
	tk := f.start(t, "a", "pkg/a")
	require.NoError(t, os.MkdirAll(filepath.Join(tk.Worktree, "bin"), dirMode))
	require.NoError(t, os.WriteFile(filepath.Join(tk.Worktree, "bin", "tool"), []byte("built\n"), fileMode))
	f.Run("config", "status.showUntrackedFiles", "no")

	_, rm, err := remove(f, "a", false)

	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(f.Common, "collab", "kept", "a", "bin", "tool"))
	assert.NotEmpty(t, rm.Kept)
}
