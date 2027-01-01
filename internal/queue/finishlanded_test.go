package queue_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func gitCall(name, sub string) func(args []string) bool {
	return func(args []string) bool { return len(args) > 1 && args[0] == name && args[1] == sub }
}

// TestLandFinishesLandedTaskAfterCrash covers a crash after markLanded and before the landed entry.
// Lean: Collab.Landing.recover_complete.
func TestLandFinishesLandedTaskAfterCrash(t *testing.T) {
	t.Parallel()
	cases := []struct {
		match func(args []string) bool
		name  string
	}{
		{name: "good worktree removal failed before the crash", match: gitCall("worktree", "remove")},
		{name: "edge branch moved to the head before the crash", match: gitCall("branch", "-d")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, plainCfg, nil)
			e.addTask("a", map[string]string{"a.txt": "a\n"})
			e.opts.Git = &failOnce{Runner: e.repo.Git, match: tc.match}
			e.opts.Reg = failJournal{Registry: testrepo.Patient{FS: e.reg}, event: queue.EventLanded}

			_, err := e.land(context.Background())
			require.ErrorIs(t, err, errCrash)
			require.Equal(t, registry.StateLanded, e.task("a").State)
			require.Empty(t, e.events(queue.EventLanded))
			tip := e.baseSHA()
			e.restoreDeps()

			out := e.mustLand()

			require.Len(t, out, 1)
			assert.Equal(t, "a", out[0].Task)
			assert.Equal(t, registry.StateLanded, out[0].State)
			assert.Contains(t, out[0].Detail, "recovered")
			assert.Equal(t, tip, e.baseSHA(), "finishing must not move the base")
			assert.NoDirExists(t, e.worktreePath("a"))
			assert.False(t, e.branchExists("a"))
			landed := e.events(queue.EventLanded)
			require.Len(t, landed, 1)
			assert.Equal(t, "true", landed[0].Fields[queue.FieldRecovered])
			assert.Equal(t, tip, landed[0].Fields[queue.FieldHead])
			assert.Empty(t, e.mustLand(), "a closed landing is not finished twice")
		})
	}
}
