package queue_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// With optional locks off, git status does not write the refreshed index back.
func TestLandRefreshesStatDirtyBaseIndex(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, map[string]string{"a.txt": "a\n"})
	e.addTask("t1", map[string]string{"a.txt": "b\n"})
	e.opts.Git = gitx.Exec{Env: append([]string{"GIT_OPTIONAL_LOCKS=0"}, e.repo.Env...)}
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(filepath.Join(e.repo.Dir, "a.txt"), old, old))

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
}
