package hook_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestCheckCommitFirstCommit(t *testing.T) {
	t.Parallel()
	r := testrepo.New(t)
	dir := t.TempDir()
	r.Run("init", "-b", "main", dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".collab.yaml"), []byte("base: main\n"), 0o600))
	r.Run("-C", dir, "add", ".collab.yaml")

	d, err := hook.CheckCommit(context.Background(), r.Git, open, dir)

	require.NoError(t, err)
	assert.True(t, d.Allow)
}
