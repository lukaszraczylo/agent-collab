package cmdx_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
)

func TestShRun(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		output  string
		env     []string
		code    int
	}{
		{name: "good: output and zero exit", command: "printf hello", output: "hello"},
		{name: "good: env reaches the command", command: `printf "$COLLAB_X"`, env: []string{"COLLAB_X=1"}, output: "1"},
		{name: "good: stderr is captured", command: "printf oops >&2", output: "oops"},
		{name: "bad: non-zero exit is a result", command: "printf no; exit 3", output: "no", code: 3},
		{name: "edge: unknown command", command: "collab-no-such-command-xyz 2>/dev/null", code: 127},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res, err := cmdx.Sh{Env: tt.env}.Run(context.Background(), t.TempDir(), tt.command)
			require.NoError(t, err)
			assert.Equal(t, tt.output, res.Output)
			assert.Equal(t, tt.code, res.Code)
		})
	}
}

func TestShRunInDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	res, err := cmdx.Sh{}.Run(context.Background(), dir, "touch marker && ls")
	require.NoError(t, err)
	assert.Equal(t, "marker\n", res.Output)
}

func TestShRunMissingDir(t *testing.T) {
	t.Parallel()
	_, err := cmdx.Sh{}.Run(context.Background(), t.TempDir()+"/absent", "true")
	require.Error(t, err)
}

func TestShRunInterrupted(t *testing.T) {
	t.Parallel()
	t.Run("bad cancelled context is an error", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()
		res, err := cmdx.Sh{}.Run(ctx, t.TempDir(), "printf partial; sleep 30")
		require.ErrorIs(t, err, context.Canceled)
		assert.NotEqual(t, 0, res.Code)
	})
	t.Run("bad expired deadline is an error", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := cmdx.Sh{}.Run(ctx, t.TempDir(), "sleep 30")
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
	t.Run("bad shell killed by a signal is an error", func(t *testing.T) {
		t.Parallel()
		_, err := cmdx.Sh{}.Run(context.Background(), t.TempDir(), "kill -9 $$")
		require.ErrorContains(t, err, "signal")
	})
	t.Run("good a child that dies of a signal is a plain exit code", func(t *testing.T) {
		t.Parallel()
		res, err := cmdx.Sh{}.Run(context.Background(), t.TempDir(), "sh -c 'kill -9 $$'; exit $?")
		require.NoError(t, err)
		assert.Equal(t, 137, res.Code)
	})
}
