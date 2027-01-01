package queue_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// A user config that hides untracked files must not hide them from the queue.
func TestLandWithHiddenUntrackedFiles(t *testing.T) {
	t.Parallel()
	hide := func(e *env) { e.repo.Run("config", "status.showUntrackedFiles", "no") }

	t.Run("keep files survive the landing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "base: main\nkeep:\n  - notes\n", map[string]string{".gitignore": "notes/\n"})
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		notes := filepath.Join(e.worktreePath("a"), "notes")
		require.NoError(t, os.MkdirAll(notes, dirMode))
		require.NoError(t, os.WriteFile(filepath.Join(notes, "n.txt"), []byte("n\n"), fileMode))
		hide(e)

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
		assert.FileExists(t, filepath.Join(e.common, "collab", "kept", "a", "notes", "n.txt"))
	})

	t.Run("a new generated file is committed", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, generatedCfg, map[string]string{"src/seed.txt": "s\n"})
		e.addTask("a", map[string]string{"src/a.txt": "a\n"})
		hide(e)

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
		assert.Equal(t, "a.txt\nseed.txt", e.git(e.common, "show", "refs/heads/main:manifest.txt"))
	})

	t.Run("a late untracked file bounces the task", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		task := e.addTask("a", map[string]string{"a.txt": "a\n"})
		require.NoError(t, os.WriteFile(filepath.Join(task.Worktree, "stray.txt"), []byte("s\n"), fileMode))
		hide(e)

		out := e.mustLand()

		require.Len(t, out, 1)
		assert.Equal(t, registry.StateActive, out[0].State)
		assert.Contains(t, out[0].Detail, "uncommitted")
		assert.FileExists(t, filepath.Join(task.Worktree, "stray.txt"))
	})
}
