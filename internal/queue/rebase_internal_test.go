package queue

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

func TestAbortRebaseAcceptsThatNoneRuns(t *testing.T) {
	t.Parallel()
	repo := testrepo.New(t)
	l := &lander{o: Options{Git: repo.Git}}

	require.NoError(t, l.abortRebase(context.Background(), repo.Dir))
}
