package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

func (h *harness) landRoot() string { return filepath.Join(h.repo.Dir, ".worktrees", ".land") }

func (h *harness) branchListed(id string) bool {
	return h.gitIn(h.repo.Dir, "branch", "--list", "agent/"+id) != ""
}

func TestScenarioLandTreeHasNoGitSegment(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "pwd.txt")
	h := newHarness(t, "base: main\ngates:\n  - pwd > '"+out+"'\n", map[string]string{"pkg/.keep": ""})
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})

	r := h.base("land")

	require.Equal(t, cli.ExitOK, r.code, r.out+r.err)
	got, err := os.ReadFile(out) // #nosec G304 -- path made by this test
	require.NoError(t, err)
	dir := strings.TrimSpace(string(got))
	assert.NotContains(t, strings.Split(filepath.ToSlash(dir), "/"), ".git")
	assert.Equal(t, filepath.Join(h.landRoot(), "a"), dir)
	assert.NoDirExists(t, dir, "the landed tree is removed")
	assert.Empty(t, h.gitIn(h.repo.Dir, "status", "--porcelain"), "the land root is excluded from status")
}

func TestScenarioLegacyLandLeftover(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	legacy := filepath.Join(h.repo.Dir, ".git", "collab", "land", "a")
	require.NoError(t, os.MkdirAll(filepath.Dir(legacy), dirMode))
	h.gitIn(h.repo.Dir, "worktree", "add", "--detach", legacy, "main")

	d := h.base("doctor")
	assert.Contains(t, d.out+d.err, "land-leftover")
	assert.Contains(t, d.out+d.err, legacy)

	r := h.base("land")

	require.Equal(t, cli.ExitOK, r.code, r.out+r.err)
	assert.NoDirExists(t, legacy)
	assert.NotContains(t, h.gitIn(h.repo.Dir, "worktree", "list", "--porcelain"), legacy)
	d = h.base("doctor")
	assert.NotContains(t, d.out+d.err, "land-leftover")
}

func TestScenarioDoctorIgnoresLandRoot(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.mustOK(h.base("land"))
	require.DirExists(t, h.landRoot(), "a landing leaves its root behind")

	d := h.base("doctor")

	assert.NotContains(t, d.out+d.err, ".land")
	assert.NotContains(t, d.out+d.err, "orphan")
	assert.NotContains(t, d.out+d.err, "leftover")
}

func TestScenarioAbandonRemove(t *testing.T) {
	t.Parallel()

	t.Run("clean task leaves no worktree and no branch", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		wt := h.start("a", "pkg/a")

		r := h.base("abandon", "--remove", "a")

		require.Equal(t, cli.ExitOK, r.code, r.out+r.err)
		assert.Contains(t, r.out, "removed worktree "+wt)
		assert.Contains(t, r.out, "removed branch agent/a")
		assert.NoDirExists(t, wt)
		assert.False(t, h.branchListed("a"))
		assert.NotContains(t, h.gitIn(h.repo.Dir, "worktree", "list", "--porcelain"), wt)
	})

	t.Run("unlanded commits are refused without discard", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		wt := h.start("a", "pkg/a")
		h.commitIn(wt, "work", map[string]string{"pkg/a/x.txt": "x\n"})

		r := h.base("abandon", "--remove", "a")

		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "not on the base branch")
		assert.DirExists(t, wt)
		assert.True(t, h.branchListed("a"))

		r = h.base("abandon", "--remove", "--discard", "a")

		require.Equal(t, cli.ExitOK, r.code, r.out+r.err)
		assert.NoDirExists(t, wt)
		assert.False(t, h.branchListed("a"))
	})

	t.Run("plain abandon keeps the worktree", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		wt := h.start("a", "pkg/a")

		r := h.base("abandon", "a")

		require.Equal(t, cli.ExitOK, r.code, r.out+r.err)
		assert.DirExists(t, wt)
		assert.True(t, h.branchListed("a"))
	})

	t.Run("discard without remove is a usage error", func(t *testing.T) {
		t.Parallel()
		h := newCollab(t)
		h.start("a", "pkg/a")

		r := h.base("abandon", "--discard", "a")

		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "--discard needs --remove")
	})
}
