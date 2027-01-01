package queue_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestLandMarksRegenerateCommitForHooks(t *testing.T) {
	t.Parallel()
	e := newEnv(t, generatedCfg, generatedSeed())
	e.addTask("c", map[string]string{"src/c.txt": "c\n"})
	seen := filepath.Join(t.TempDir(), "seen")
	hook := "#!/bin/sh\necho \"$(git log -1 --format=%s)|$(git config --get " + queue.LandingKey + ")\" >> " + seen + "\n"
	hooks := filepath.Join(e.common, "hooks")
	require.NoError(t, os.MkdirAll(hooks, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(hooks, "post-commit"), []byte(hook), 0o700)) // #nosec G306 -- a hook must be executable

	out := e.mustLand()

	require.Len(t, out, 1)
	require.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	got, err := os.ReadFile(seen) // #nosec G304 -- test file
	require.NoError(t, err)
	assert.Contains(t, string(got), "chore: regenerate manifest.txt|true\n")
}
