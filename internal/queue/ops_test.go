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

func TestDirtyBaseRefusedBeforeGates(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "counter")
	e := newEnv(t, "base: main\ngates:\n  - 'echo run >> "+counter+"'\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	before := e.baseSHA()
	require.NoError(t, os.WriteFile(filepath.Join(e.repo.Dir, "README.md"), []byte("local edit\n"), fileMode))

	out, err := e.land(context.Background())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "README.md")
	assert.Empty(t, out)
	assert.NoFileExists(t, counter, "a gate ran against a dirty base")
	assert.Equal(t, registry.StateQueued, e.task("t1").State)
	assert.Equal(t, before, e.baseSHA())
	e.requireNoLandDirs()
}
