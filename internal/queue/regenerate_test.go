package queue_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

// A regenerate command that does not end by itself rejects its task on both paths that run it:
// after the rebase and while the rebase resolves a generated file.
func TestLandRegenerateThatDoesNotFinishRejectsAndRunContinues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config string
		body   string
		class  string
		reason string
	}{
		{name: "bad timed out", config: "gate_timeout: 2s\n", body: "sleep 30", class: queue.ClassTimeout, reason: "timed out"},
		{name: "bad killed by a signal", body: "kill -9 $$", class: queue.ClassTest, reason: "killed by a signal"},
	}
	for _, tt := range tests {
		for _, conflict := range []bool{false, true} {
			name := tt.name + " after the rebase"
			if conflict {
				name = tt.name + " while resolving"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				cfg := "base: main\n" + tt.config + "generated:\n  - path: manifest.txt\n" +
					"    regenerate: 'if [ -f src/stop ]; then " + tt.body + "; fi; ls src > manifest.txt'\n"
				e := newEnv(t, cfg, generatedSeed())
				bad := map[string]string{"src/stop": "x\n"}
				if conflict {
					bad["manifest.txt"] = "stop\n"
					e.addTask("t0", map[string]string{"src/a.txt": "a\n", "manifest.txt": "a.txt\nseed.txt\n"})
				}
				e.addTask("t1", bad)
				e.addTask("t2", map[string]string{"src/c.txt": "c\n"})

				start := time.Now()
				out := e.mustLand()

				assert.Less(t, time.Since(start), 25*time.Second)
				require.GreaterOrEqual(t, len(out), 2)
				rejected, next := out[len(out)-2], out[len(out)-1]
				assert.Equal(t, registry.StateRejected, rejected.State, rejected.Detail)
				assert.Equal(t, registry.StateLanded, next.State, next.Detail)
				events := e.events(queue.EventRejected)
				require.Len(t, events, 1)
				assert.Equal(t, tt.class, events[0].Fields[queue.FieldReasonClass])
				assert.Contains(t, events[0].Fields[queue.FieldReason], tt.reason)
				assert.Contains(t, events[0].Fields[queue.FieldGate], "regenerate manifest.txt")
				e.requireNoLandDirs()
			})
		}
	}
}

func TestLandCancelledDuringRegenerateKeepsTaskQueued(t *testing.T) {
	t.Parallel()
	started := filepath.Join(t.TempDir(), "started")
	cfg := "base: main\ngenerated:\n  - path: manifest.txt\n    regenerate: 'touch " + started + "; sleep 30'\n"
	e := newEnv(t, cfg, generatedSeed())
	e.addTask("t1", map[string]string{"src/a.txt": "a\n"})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		defer cancel()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(started); err == nil {
				return
			}
		}
	}()

	_, err := e.land(ctx)

	require.ErrorIs(t, err, context.Canceled)
	require.FileExists(t, started)
	assert.Equal(t, registry.StateQueued, e.task("t1").State)
	assert.Empty(t, e.events(queue.EventRejected))
}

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
