package queue_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func TestLandingMarkerTracksPhases(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "", nil)
	marker := queue.CurrentPath(e.common)
	snap := filepath.Join(t.TempDir(), "snap.json")
	e.repo.Write(".collab.yaml", "base: main\ngates:\n  - 'cp "+marker+" "+snap+"'\n")
	e.repo.Commit("config", ".collab.yaml")
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	var phases []string
	e.opts.Checks = append(e.opts.Checks, &fakeCheck{name: "probe", run: func() {
		cur, ok, err := queue.ReadCurrent(e.common)
		if err == nil && ok {
			phases = append(phases, cur.Phase)
		}
	}})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, []string{queue.PhaseChecks}, phases)
	assert.NoFileExists(t, marker, "marker must go when the run ends")
	data, err := os.ReadFile(snap) // #nosec G304 -- test path under t.TempDir
	require.NoError(t, err)
	assert.Contains(t, string(data), `"task":"t1"`)
	assert.Contains(t, string(data), `"phase":"gates"`)
}

func TestLandingMarkerClearedAfterRejection(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "base: main\ngates:\n  - 'exit 1'\n", nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateRejected, out[0].State)
	assert.NoFileExists(t, queue.CurrentPath(e.common))
}

func TestLandingMarkerClearedAfterFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.addTask("t1", map[string]string{"a.txt": "a\n"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.opts.Checks = append(e.opts.Checks, &fakeCheck{name: "cancel", run: cancel})

	_, err := e.land(ctx)

	require.Error(t, err)
	assert.NoFileExists(t, queue.CurrentPath(e.common))
}

func TestReadCurrent(t *testing.T) {
	t.Parallel()
	t.Run("missing file", func(t *testing.T) {
		t.Parallel()
		_, ok, err := queue.ReadCurrent(t.TempDir())
		require.NoError(t, err)
		assert.False(t, ok)
	})
	t.Run("corrupt file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Dir(queue.CurrentPath(dir)), dirMode))
		require.NoError(t, os.WriteFile(queue.CurrentPath(dir), []byte("{"), fileMode))
		_, _, err := queue.ReadCurrent(dir)
		require.Error(t, err)
	})
	t.Run("liveness", func(t *testing.T) {
		t.Parallel()
		assert.True(t, queue.Current{PID: os.Getpid()}.Alive())
		assert.False(t, queue.Current{}.Alive())
	})
}

func TestCurrentHeadField(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		body    string
		want    string
		wantKey bool
	}{
		{name: "head is read", body: `{"task":"a","phase":"gates","pid":1,"head":"abc123"}`, want: "abc123", wantKey: true},
		{name: "marker of an older run has no head", body: `{"task":"a","phase":"gates","pid":1}`, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Dir(queue.CurrentPath(dir)), dirMode))
			require.NoError(t, os.WriteFile(queue.CurrentPath(dir), []byte(tc.body), fileMode))
			cur, ok, err := queue.ReadCurrent(dir)
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, tc.want, cur.Head)
			data, err := json.Marshal(cur)
			require.NoError(t, err)
			assert.Equal(t, tc.wantKey, strings.Contains(string(data), `"head"`), "an empty head stays out of the file")
		})
	}
}
