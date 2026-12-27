package queue_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestLandDoesNotMoveOtherBranches(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.git(e.common, "config", "rebase.updateRefs", "true")
	e.addTask("t1", map[string]string{"a.txt": "a\n"}, map[string]string{"b.txt": "b\n"})
	mid := e.git(e.worktreePath("t1"), "rev-parse", "HEAD~1")
	e.git(e.common, "branch", "side", mid)
	e.commitOnMain("main moves", map[string]string{"m.txt": "m\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
	assert.Equal(t, mid, e.git(e.common, "rev-parse", "refs/heads/side"))
}
