package queue

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestAbortRebaseAcceptsThatNoneRuns(t *testing.T) {
	t.Parallel()
	repo := testrepo.New(t)
	l := &lander{o: Options{Git: repo.Git}}

	require.NoError(t, l.abortRebase(context.Background(), repo.Dir))
}

// The hooks of a rebase read LandingKey from the config of the git process that runs them.
func TestRebaseCmdMarksLanding(t *testing.T) {
	t.Parallel()
	repo := testrepo.New(t)
	l := &lander{o: Options{Git: repo.Git}}

	out, err := l.rebaseCmd(context.Background(), repo.Dir, "config", "--get", LandingKey)

	require.NoError(t, err)
	assert.Equal(t, "true", out)
}
