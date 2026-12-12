package queue_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func (e *env) rejectedDir(id string) string { return filepath.Join(e.common, "collab", "rejected", id) }

func TestRejectedLandingKeepsArtifacts(t *testing.T) {
	t.Parallel()
	failFlag := filepath.Join(t.TempDir(), "fail")
	require.NoError(t, os.WriteFile(failFlag, nil, fileMode))
	gate := "mkdir -p out && echo report > out/report.txt && echo note > note.txt && echo gate-said-no && test ! -f " + failFlag
	e := newEnv(t, "base: main\nartifacts:\n  - out\n  - note.txt\n  - missing.txt\ngates:\n  - '"+gate+"'\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateRejected, out[0].State)
	dir := e.rejectedDir("t1")
	assert.Contains(t, out[0].Detail, dir, "the detail names the directory")
	assert.FileExists(t, filepath.Join(dir, "out", "report.txt"))
	assert.FileExists(t, filepath.Join(dir, "note.txt"))
	assert.NoFileExists(t, filepath.Join(dir, "missing.txt"))
	log, err := os.ReadFile(filepath.Join(dir, "gate.log")) // #nosec G304 -- test path
	require.NoError(t, err)
	assert.Contains(t, string(log), "gate-said-no")
	assert.Contains(t, e.task("t1").Detail, dir)
	e.requireNoLandDirs()

	// The next landing attempt of the task clears the old directory first.
	require.NoError(t, os.Remove(failFlag))
	e.setTask("t1", func(tk *registry.Task) { tk.State, tk.QueuedAt = registry.StateQueued, e.clock.Now() })
	out = e.mustLand()
	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	assert.NoDirExists(t, dir)
}

func TestRejectedByCheckKeepsArtifacts(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "base: main\nartifacts:\n  - a.txt\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	e.opts.Checks = append(e.opts.Checks, failFor{id: "t1", err: context.DeadlineExceeded})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateRejected, out[0].State)
	assert.FileExists(t, filepath.Join(e.rejectedDir("t1"), "a.txt"))
}

func TestNoArtifactsWithoutConfigOrOnLanding(t *testing.T) {
	t.Parallel()
	t.Run("no artifacts key", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "base: main\ngates:\n  - 'exit 1'\n", nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		out := e.mustLand()
		require.Len(t, out, 1)
		assert.NotContains(t, out[0].Detail, "artifacts")
		assert.NoDirExists(t, e.rejectedDir("t1"))
	})
	t.Run("landed task keeps nothing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "base: main\nartifacts:\n  - a.txt\n", nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		out := e.mustLand()
		require.Len(t, out, 1)
		assert.Equal(t, registry.StateLanded, out[0].State)
		assert.NoDirExists(t, e.rejectedDir("t1"))
	})
}

func TestArtifactThroughSymlinkedDirStaysOutside(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(outside, "logs"), 0o750))
	keep := filepath.Join(outside, "logs", "x.txt")
	require.NoError(t, os.WriteFile(keep, []byte("x"), fileMode))
	e := newEnv(t, "base: main\nartifacts:\n  - build/logs\ngates:\n  - '"+e0Gate(outside, "build")+"'\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateRejected, out[0].State)
	assert.Contains(t, out[0].Detail, "build/logs")
	assert.FileExists(t, keep)
	assert.NoFileExists(t, filepath.Join(e.rejectedDir("t1"), "build", "logs", "x.txt"))

	e.setTask("t1", func(tk *registry.Task) { tk.State, tk.QueuedAt = registry.StateQueued, e.clock.Now() })
	out = e.mustLand()
	require.Len(t, out, 1)
	assert.FileExists(t, keep, "the next attempt must not delete files outside the tree")
}

func TestArtifactSymlinkAsFinalComponentMovesOnlyTheLink(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	keep := filepath.Join(outside, "x.txt")
	require.NoError(t, os.WriteFile(keep, []byte("x"), fileMode))
	e := newEnv(t, "base: main\nartifacts:\n  - link\ngates:\n  - '"+e0Gate(outside, "link")+"'\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateRejected, out[0].State)
	info, err := os.Lstat(filepath.Join(e.rejectedDir("t1"), "link"))
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "the link itself is kept")
	assert.FileExists(t, keep)
	e.setTask("t1", func(tk *registry.Task) { tk.State, tk.QueuedAt = registry.StateQueued, e.clock.Now() })
	e.mustLand()
	assert.FileExists(t, keep)
}

func e0Gate(outside, link string) string {
	return "ln -s " + outside + " " + link + " && exit 1"
}
