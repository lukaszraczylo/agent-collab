package queue_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// addIgnoredTask queues a task that tracks path although .gitignore covers it.
func (e *env) addIgnoredTask(id, path string) {
	e.t.Helper()
	e.addTask(id, map[string]string{"a.txt": "a\n"})
	wt := e.worktreePath(id)
	full := filepath.Join(wt, path)
	require.NoError(e.t, os.MkdirAll(filepath.Dir(full), dirMode))
	require.NoError(e.t, os.WriteFile(full, []byte("task\n"), fileMode))
	e.git(wt, "add", "-f", "--", path)
	e.git(wt, "commit", "-m", "add ignored")
	e.setTask(id, func(task *registry.Task) { task.SubmittedSHA = e.git(wt, "rev-parse", "HEAD") })
}

func TestLandHoldsForIgnoredBaseFiles(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		added string
		local string
		held  bool
	}{
		{name: "bad same path", added: "x.ign", local: "x.ign", held: true},
		{name: "bad ignored file where a directory goes", added: "d.ign/f", local: "d.ign", held: true},
		{name: "bad ignored directory where a file goes", added: "d.ign", local: "d.ign/f", held: true},
		{name: "edge other letter case", added: "x.ign", local: "X.ign", held: true},
		{name: "good unrelated ignored file", added: "x.ign", local: "y.ign"},
		{name: "good ignored sibling", added: "d.ign/f", local: "d.ign/g"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, plainCfg, map[string]string{".gitignore": "*.ign\n"})
			e.addIgnoredTask("t1", tc.added)
			local := filepath.Join(e.repo.Dir, tc.local)
			require.NoError(t, os.MkdirAll(filepath.Dir(local), dirMode))
			require.NoError(t, os.WriteFile(local, []byte("local\n"), fileMode))
			before := e.baseSHA()

			out := e.mustLand()

			require.Len(t, out, 1)
			body, err := os.ReadFile(local) // #nosec G304 -- fixture path
			require.NoError(t, err)
			assert.Equal(t, "local\n", string(body))
			if !tc.held {
				assert.Equal(t, registry.StateLanded, out[0].State, out[0].Detail)
				return
			}
			assert.Equal(t, registry.StateQueued, out[0].State, out[0].Detail)
			assert.Equal(t, []string{tc.local}, out[0].Held)
			assert.Equal(t, before, e.baseSHA())
			assert.Len(t, e.events(queue.EventBaseBlocked), 1)
		})
	}
}

// The file appears after the hold check, so only the merge can protect it.
func TestFastForwardKeepsLateIgnoredFile(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, map[string]string{".gitignore": "*.ign\n"})
	e.addIgnoredTask("t1", "x.ign")
	local := filepath.Join(e.repo.Dir, "x.ign")
	e.opts.Checks = []check.Check{&fakeCheck{name: "late", run: func() {
		assert.NoError(t, os.WriteFile(local, []byte("local\n"), fileMode))
	}}}
	before := e.baseSHA()

	_, err := e.land(context.Background())

	require.Error(t, err)
	assert.Equal(t, before, e.baseSHA())
	body, err := os.ReadFile(local) // #nosec G304 -- fixture path
	require.NoError(t, err)
	assert.Equal(t, "local\n", string(body))
}
