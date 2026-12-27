package queue_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestCleanupChecksWorktreeHead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		move []string
		kept bool
	}{
		{name: "bad detached head with a new commit", move: []string{"checkout", "--detach"}, kept: true},
		{name: "bad other branch with a new commit", move: []string{"checkout", "-b", "other"}, kept: true},
		{name: "good detached head at the submitted tip", move: []string{"checkout", "--detach"}},
		{name: "edge detached head behind the submitted tip", move: []string{"checkout", "--detach", "HEAD~1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, plainCfg, nil)
			e.addTask("t1", map[string]string{"a.txt": "a\n"}, map[string]string{"b.txt": "b\n"})
			wt := e.worktreePath("t1")
			e.git(wt, tc.move...)
			if tc.kept {
				e.commitIn(wt, "after submit", map[string]string{"late.txt": "late\n"})
			}
			late := e.git(wt, "rev-parse", "HEAD")

			out := e.mustLand()

			require.Len(t, out, 1)
			require.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
			if !tc.kept {
				assert.NoDirExists(t, wt)
				assert.False(t, e.branchExists("t1"))
				return
			}
			assert.Contains(t, out[0].Detail, "kept")
			assert.Contains(t, out[0].Detail, late)
			assert.True(t, e.branchExists("t1"))
			require.DirExists(t, wt)
			assert.Equal(t, late, e.git(wt, "rev-parse", "HEAD"))
		})
	}
}
