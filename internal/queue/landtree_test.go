package queue_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func segments(p string) []string { return strings.Split(filepath.ToSlash(p), "/") }

func TestLandRootLayout(t *testing.T) {
	t.Parallel()

	t.Run("normal clone", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		root := queue.LandRoot(e.common)
		assert.Equal(t, filepath.Join(e.dir, ".worktrees", ".land"), root)
		assert.NotContains(t, segments(root), ".git")
	})

	t.Run("bare layout", func(t *testing.T) {
		t.Parallel()
		e := newBareEnv(t, plainCfg, nil)
		root := queue.LandRoot(e.common)
		assert.Equal(t, filepath.Join(e.common, "trees", ".land"), root)
		assert.NotContains(t, segments(root), ".git")
	})
}

func TestLandUsesRootOutsideGitDir(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "pwd.txt")
	e := newEnv(t, "base: main\ngates:\n  - pwd > '"+out+"'\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})

	res := e.mustLand()

	require.Len(t, res, 1)
	require.Equal(t, registry.StateLanded, res[0].State)
	got, err := os.ReadFile(out) // #nosec G304 -- path made by this test
	require.NoError(t, err)
	dir := strings.TrimSpace(string(got))
	assert.NotContains(t, segments(dir), ".git")
	assert.Equal(t, e.landDir("t1"), dir)
	e.requireNoLandDirs()
}

func TestEnsureLandRootExcludes(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)

	root, err := queue.EnsureLandRoot(t.Context(), e.opts.Git, e.common)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "x"), []byte("x\n"), 0o600))

	assert.Empty(t, e.git(e.dir, "status", "--porcelain", "--", ".worktrees"))
	_, err = queue.EnsureLandRoot(t.Context(), e.opts.Git, e.common)
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(e.common, "info", "exclude"))
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(data), "/.worktrees/"), "exclude entry added once")
}

func TestLandClearsLegacyLeftover(t *testing.T) {
	t.Parallel()

	t.Run("registered legacy worktree", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		legacy := filepath.Join(queue.LegacyLandRoot(e.common), "t1")
		require.NoError(t, os.MkdirAll(filepath.Dir(legacy), 0o750))
		e.git(e.common, "worktree", "add", "--detach", legacy, baseBranch)

		res := e.mustLand()

		require.Len(t, res, 1)
		assert.Equal(t, registry.StateLanded, res[0].State)
		assert.NoDirExists(t, legacy)
		assert.NotContains(t, e.git(e.common, "worktree", "list", "--porcelain"), legacy)
	})

	t.Run("plain legacy directory", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		legacy := filepath.Join(queue.LegacyLandRoot(e.common), "t1")
		require.NoError(t, os.MkdirAll(legacy, 0o750))

		e.mustLand()

		assert.NoDirExists(t, legacy)
	})
}

func TestLandTreeOfTaskNamedLikeThrowawayTree(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"ahead-x", "ratchet-x"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, plainCfg, nil)
			e.addTask(id, map[string]string{"a.txt": "a\n"})

			res := e.mustLand()

			require.Len(t, res, 1)
			assert.Equal(t, registry.StateLanded, res[0].State, res[0].Detail)
			e.requireNoLandDirs()
		})
	}
}
