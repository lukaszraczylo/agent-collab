package hook_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func caseInsensitive(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "probe"), nil, fileMode))
	_, err := os.Lstat(filepath.Join(dir, "PROBE"))
	return err == nil
}

func TestCheckWriteIgnoresLetterCaseWhenDenying(t *testing.T) {
	t.Parallel()
	t.Run("bad claimed path in another case", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		wt := e.worktree(t, "feat", "feature/x")
		assert.False(t, checkWrite(t, e, filepath.Join(wt, "PKG", "A", "x.go")).Allow)
	})
	t.Run("bad protected path in another case", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		assert.False(t, checkWrite(t, e, filepath.Join(wt, ".Collab.yaml")).Allow)
	})
	t.Run("bad withdrawn worktree in another case", func(t *testing.T) {
		t.Parallel()
		if !caseInsensitive(t) {
			t.Skip("needs a case-insensitive file system")
		}
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		task, err := e.reg.Get("a")
		require.NoError(t, err)
		task.State, task.Owner = registry.StateAbandoned, "peer"
		require.NoError(t, e.reg.Put(task))
		offers := filepath.Join(e.Dir, ".git", "collab", "offers")
		require.NoError(t, os.MkdirAll(offers, dirMode))
		require.NoError(t, os.WriteFile(filepath.Join(offers, "a.json"), []byte(`{"task":"a","from":"s1","from_label":"lead",`+
			`"to":"s2","to_label":"peer","socket":"/tmp/s.sock","brief":"b","state":"withdrawn"}`), fileMode))
		d := checkWrite(t, e, filepath.Join(e.Dir, ".WORKTREES", "A", "pkg", "a", "x.go"))
		assert.False(t, d.Allow, d.Reason)
	})
}

// A root scope leaves only the protected list to stop a write.
func TestCheckWriteRootScopeProtectedCase(t *testing.T) {
	t.Parallel()
	e := newConfigured(t, "protect:\n  - deploy\n")
	wt := e.task(t, "a", registry.StateActive, ".")
	assert.False(t, checkWrite(t, e, filepath.Join(wt, "deploy", "x")).Allow)
	assert.False(t, checkWrite(t, e, filepath.Join(wt, "Deploy", "x")).Allow)
}

// Lean: Collab.Policy.refusal_without_drift_is_spelling.
func TestCheckWriteSharedPathInAnotherCase(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wt := e.task(t, "a", registry.StateActive, ".")
	e.task(t, "b", registry.StateActive, "go.mod")
	assert.True(t, checkWrite(t, e, filepath.Join(wt, "go.mod")).Allow)
	d := checkWrite(t, e, filepath.Join(wt, "Go.mod"))
	assert.False(t, d.Allow)
	assert.Contains(t, d.Reason, `"b"`)
	assert.Contains(t, d.Reason, "letter case")
	assert.NotContains(t, d.Reason, "changed after")
}
