package queue_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedState writes a state file or directory under <common>/collab/<sub> with a given age.
func seedState(t *testing.T, common, sub, name string, dir bool, age time.Duration) {
	t.Helper()
	p := filepath.Join(common, "collab", sub, name)
	if dir {
		require.NoError(t, os.MkdirAll(p, dirMode))
	} else {
		require.NoError(t, os.MkdirAll(filepath.Dir(p), dirMode))
		require.NoError(t, os.WriteFile(p, []byte("x\n"), fileMode))
	}
	at := time.Now().Add(-age)
	require.NoError(t, os.Chtimes(p, at, at))
}

func exists(t *testing.T, common, sub, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(common, "collab", sub, name))
	return err == nil
}

func TestLandPrunesLogsAndRejectedToRetention(t *testing.T) {
	t.Parallel()
	tests := []struct {
		kept map[string]bool // log name -> must exist after the run
		name string
		cfg  string
	}{
		{map[string]bool{"old1.log": false, "old2.log": false, "old3.log": true, "old4.log": true},
			"retention 2 keeps the newest two", "base: main\nlog_retention: 2\n"},
		{map[string]bool{"old1.log": true, "old2.log": true, "old3.log": true, "old4.log": true},
			"retention 0 keeps all", "base: main\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, tc.cfg, nil)
			for i, n := range []string{"old1", "old2", "old3", "old4"} {
				age := time.Duration(10-i) * time.Hour
				seedState(t, e.common, "logs", n+".log", false, age)
				seedState(t, e.common, "rejected", n, true, age)
			}
			e.addTask("t1", map[string]string{"a.txt": "a\n"})

			e.mustLand()

			for name, want := range tc.kept {
				assert.Equal(t, want, exists(t, e.common, "logs", name), name)
				assert.Equal(t, want, exists(t, e.common, "rejected", name[:len(name)-len(".log")]), name)
			}
		})
	}
}

func TestLandKeepsLogOfQueuedTaskWhilePruning(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "base: main\nlog_retention: 1\nprotect:\n  - infra\n", nil)
	seedState(t, e.common, "logs", "held.log", false, 100*time.Hour)
	seedState(t, e.common, "logs", "old1.log", false, 50*time.Hour)
	seedState(t, e.common, "logs", "old2.log", false, 40*time.Hour)
	e.addTask("held", map[string]string{"infra/x.txt": "x\n"})
	e.addTask("free", map[string]string{"free.txt": "f\n"})

	e.mustLand()

	assert.True(t, exists(t, e.common, "logs", "held.log"), "a queued task keeps its log")
	assert.True(t, exists(t, e.common, "logs", "old2.log"), "the newest entry stays")
	assert.False(t, exists(t, e.common, "logs", "old1.log"))
}
