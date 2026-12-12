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
