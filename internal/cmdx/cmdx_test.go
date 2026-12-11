package cmdx_test

import (
	"context"
	"testing"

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
