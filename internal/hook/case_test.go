package hook_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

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
}

// A root scope leaves only the protected list to stop a write.
func TestCheckWriteRootScopeProtectedCase(t *testing.T) {
	t.Parallel()
	e := newConfigured(t, "protect:\n  - deploy\n")
	wt := e.task(t, "a", registry.StateActive, ".")
	assert.False(t, checkWrite(t, e, filepath.Join(wt, "deploy", "x")).Allow)
	assert.False(t, checkWrite(t, e, filepath.Join(wt, "Deploy", "x")).Allow)
}
