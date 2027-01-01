package task_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A git hook that leaves a child must not fail the step that ran it.
func TestStartWithHookThatLeavesAChild(t *testing.T) {
	t.Parallel()
	f := newFixture(t, baseConfig)
	pidFile := filepath.Join(t.TempDir(), "pid")
	// The child outlives the wait of gitx and keeps the output pipe of git open.
	hook := "#!/bin/sh\nsleep 60 &\necho $! > '" + pidFile + "'\n"
	require.NoError(t, os.WriteFile(filepath.Join(f.Common, "hooks", "post-checkout"), []byte(hook), 0o700)) // #nosec G306 -- a hook must be executable
	t.Cleanup(func() {
		raw, err := os.ReadFile(pidFile) // #nosec G304 -- fixture path
		require.NoError(t, err)
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		require.NoError(t, err)
		assert.NoError(t, syscall.Kill(pid, syscall.SIGKILL), "the child is left running")
	})

	tk := f.start(t, "a", "pkg/a")

	assert.DirExists(t, tk.Worktree)
}
