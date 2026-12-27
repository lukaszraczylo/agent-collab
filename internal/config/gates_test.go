package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/config"
)

const gatesYAML = `
gates: ["make check"]
extra_gates:
  soak: "make soak"
  bench: "make bench"
gate_paths:
  - gate: bench
    paths: ["./internal/queue/", "go.mod"]
`

func TestParseExtraGates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		yaml     string
		wantErr  string
		wantWarn string
	}{
		{name: "good full", yaml: gatesYAML},
		{name: "good extra gates without rules", yaml: "extra_gates: {bench: make bench}\n"},
		{name: "bad empty command", yaml: "extra_gates: {bench: \"  \"}\n", wantErr: "extra_gates.bench"},
		{name: "bad null command", yaml: "extra_gates:\n  bench:\n", wantErr: "extra_gates.bench"},
		{name: "bad name with space", yaml: "extra_gates: {\"a b\": x}\n", wantErr: "extra_gates"},
		{name: "bad name with comma", yaml: "extra_gates: {\"a,b\": x}\n", wantErr: "extra_gates"},
		{name: "bad name looks like a flag", yaml: "extra_gates: {\"-x\": x}\n", wantErr: "extra_gates"},
		{name: "bad command list", yaml: "extra_gates: {bench: [a]}\n", wantErr: ".collab.yaml"},
		{name: "bad rule with unknown gate", yaml: "gate_paths: [{gate: bench, paths: [a]}]\n", wantErr: "gate_paths[0].gate"},
		{name: "bad rule without paths", yaml: "extra_gates: {b: x}\ngate_paths: [{gate: b}]\n", wantErr: "gate_paths[0]"},
		{name: "bad rule path escape", yaml: "extra_gates: {b: x}\ngate_paths: [{gate: b, paths: [../a]}]\n", wantErr: "gate_paths[0].paths[0]"},
		{
			name:     "edge unknown key in a rule warns",
			yaml:     "extra_gates: {b: x}\ngate_paths: [{gate: b, paths: [a], extra: 1}]\n",
			wantWarn: "gate_paths[0].extra",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, err := config.Parse([]byte(tt.yaml))
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				var pe *config.ParseError
				assert.ErrorAs(t, err, &pe)
				return
			}
			require.NoError(t, err)
			if tt.wantWarn == "" {
				assert.Empty(t, c.Warnings)
				return
			}
			require.Len(t, c.Warnings, 1)
			assert.Contains(t, c.Warnings[0], tt.wantWarn)
		})
	}
}

func TestSelectGates(t *testing.T) {
	t.Parallel()
	c, err := config.Parse([]byte(gatesYAML))
	require.NoError(t, err)
	tests := []struct {
		name      string
		wantErr   string
		requested []string
		changed   []string
		wantNames []string
		wantCmds  []string
	}{
		{name: "good nothing selected", changed: []string{"README.md"}, wantCmds: []string{"make check"}},
		{
			name:      "good requested run after the base gates in name order",
			requested: []string{"soak", "bench"},
			wantNames: []string{"bench", "soak"},
			wantCmds:  []string{"make check", "make bench", "make soak"},
		},
		{
			name:      "good path below a rule prefix selects",
			changed:   []string{"internal/queue/verify.go"},
			wantNames: []string{"bench"},
			wantCmds:  []string{"make check", "make bench"},
		},
		{
			name:      "good requested and required once",
			requested: []string{"bench", "bench"},
			changed:   []string{"go.mod", "internal/queue/a.go"},
			wantNames: []string{"bench"},
			wantCmds:  []string{"make check", "make bench"},
		},
		{
			name:      "edge letter case does not avoid a rule",
			changed:   []string{"Internal/Queue/a.go"},
			wantNames: []string{"bench"},
			wantCmds:  []string{"make check", "make bench"},
		},
		{name: "edge sibling prefix does not select", changed: []string{"internal/queued.go"}, wantCmds: []string{"make check"}},
		{name: "bad unknown name", requested: []string{"bench", "fuzz"}, wantErr: `"fuzz"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			names, nerr := c.SelectGates(tt.requested, tt.changed)
			cmds, cerr := c.GatesFor(tt.requested, tt.changed)
			if tt.wantErr != "" {
				require.ErrorIs(t, nerr, config.ErrUnknownGate)
				require.ErrorIs(t, cerr, config.ErrUnknownGate)
				assert.Contains(t, cerr.Error(), tt.wantErr)
				assert.Nil(t, cmds)
				return
			}
			require.NoError(t, nerr)
			require.NoError(t, cerr)
			assert.Equal(t, tt.wantNames, names)
			assert.Equal(t, tt.wantCmds, cmds)
			assert.Equal(t, []string{"make check"}, c.Gates, "selection does not change the config")
		})
	}
}

func TestSelectGatesWithoutConfig(t *testing.T) {
	t.Parallel()
	c, err := config.Parse([]byte("gates: [make check]\n"))
	require.NoError(t, err)
	cmds, err := c.GatesFor(nil, []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, []string{"make check"}, cmds)
	_, err = c.GatesFor([]string{"bench"}, nil)
	assert.ErrorIs(t, err, config.ErrUnknownGate, "a gate removed from the base config fails closed")
}
