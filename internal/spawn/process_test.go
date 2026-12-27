package spawn_test

import (
	"context"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/spawn"
)

func TestTerminateSendsSIGTERM(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	require.NoError(t, spawn.Exec{}.Terminate(cmd.Process.Pid))

	var exit *exec.ExitError
	require.ErrorAs(t, cmd.Wait(), &exit)
	status, ok := exit.Sys().(syscall.WaitStatus)
	require.True(t, ok)
	assert.Equal(t, syscall.SIGTERM, status.Signal())
}

func TestTerminateRefusesGroupsAndInit(t *testing.T) {
	for _, pid := range []int{-1, 0, 1} {
		assert.Error(t, spawn.Exec{}.Terminate(pid), pid)
	}
}

func TestDetachAndWait(t *testing.T) {
	require.NoError(t, spawn.Exec{}.Detach(t.TempDir(), []string{"true"}))
	assert.Error(t, spawn.Exec{}.Detach(t.TempDir(), nil))
	assert.NoError(t, spawn.Exec{}.Wait(context.Background(), time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, spawn.Exec{}.Wait(ctx, time.Minute), context.Canceled)
}
