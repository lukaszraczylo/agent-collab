package testrepo_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestPatientLandLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("good lock released shortly after", func(t *testing.T) {
		t.Parallel()
		reg := registry.NewFS(t.TempDir())
		unlock, err := reg.LandLock(ctx, false)
		require.NoError(t, err)
		time.AfterFunc(testrepo.LockPatience/20, func() { assert.NoError(t, unlock()) })

		again, err := testrepo.Patient{FS: reg}.LandLock(ctx, false)

		require.NoError(t, err)
		require.NoError(t, again())
	})
	t.Run("bad lock that stays held", func(t *testing.T) {
		t.Parallel()
		reg := registry.NewFS(t.TempDir())
		unlock, err := reg.LandLock(ctx, false)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, unlock()) })

		_, err = testrepo.Patient{FS: reg}.LandLock(ctx, false)

		require.ErrorIs(t, err, registry.ErrBusy)
	})
}
