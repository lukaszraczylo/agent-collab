package treelock_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/treelock"
)

func TestHoldMarksTreeBusyUntilRelease(t *testing.T) {
	t.Parallel()
	tree := filepath.Join(t.TempDir(), "fib-1")

	release, err := treelock.Hold(tree)
	require.NoError(t, err)
	busy, err := treelock.Busy(tree)
	require.NoError(t, err)
	assert.True(t, busy, "a held tree must be busy")

	_, err = treelock.Hold(tree)
	require.ErrorIs(t, err, treelock.ErrBusy, "a second holder must be refused")

	require.NoError(t, release())
	busy, err = treelock.Busy(tree)
	require.NoError(t, err)
	assert.False(t, busy, "a released tree must not be busy")
	_, err = os.Stat(tree + treelock.Suffix)
	assert.ErrorIs(t, err, os.ErrNotExist, "release must remove the lock file")
}

func TestBusyIsFalseWithoutLockFile(t *testing.T) {
	t.Parallel()
	busy, err := treelock.Busy(filepath.Join(t.TempDir(), "never-held"))
	require.NoError(t, err)
	assert.False(t, busy)
}

func TestBusyIsFalseForLockFileOfDeadHolder(t *testing.T) {
	t.Parallel()
	tree := filepath.Join(t.TempDir(), "crashed")
	require.NoError(t, os.WriteFile(tree+treelock.Suffix, nil, 0o600))

	busy, err := treelock.Busy(tree)
	require.NoError(t, err)
	assert.False(t, busy, "a lock file with no live holder must not count as busy")

	release, err := treelock.Hold(tree)
	require.NoError(t, err, "a stale lock file must not block a new holder")
	require.NoError(t, release())
}

func replaceLockFile(t *testing.T, lockPath string) {
	t.Helper()
	require.NoError(t, os.Remove(lockPath))
	require.NoError(t, os.WriteFile(lockPath, nil, 0o600))
}

func TestHoldRetriesWhenLockFileWasReplaced(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		replaced  int
		wantBusy  bool
		wantCalls int
	}{
		{name: "good replaced once then held", replaced: 1, wantCalls: 2},
		{name: "good never replaced", replaced: 0, wantCalls: 1},
		{name: "bad replaced every attempt", replaced: treelock.MaxHoldAttempts, wantBusy: true, wantCalls: treelock.MaxHoldAttempts},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tree := filepath.Join(t.TempDir(), "fib-1")
			calls := 0
			stop := treelock.OnAfterLock(tree, func() {
				calls++
				if calls <= tt.replaced {
					replaceLockFile(t, tree+treelock.Suffix)
				}
			})
			defer stop()

			release, err := treelock.Hold(tree)
			assert.Equal(t, tt.wantCalls, calls)
			if tt.wantBusy {
				require.ErrorIs(t, err, treelock.ErrBusy)
				return
			}
			require.NoError(t, err)
			_, err = treelock.Hold(tree)
			require.ErrorIs(t, err, treelock.ErrBusy, "the held file must be the one on disk")
			require.NoError(t, release())
		})
	}
}
