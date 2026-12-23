package cli

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

func TestPingExempt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{"check-write", nil, true},
		{"check-commit", nil, true},
		{"hook", []string{"pre-write"}, true},
		{"version", nil, true},
		{"radar", []string{"--quiet"}, true},
		{"radar", nil, false},
		{"status", nil, false},
		{"land", nil, false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, pingExempt(tt.name, tt.args), "%s %v", tt.name, tt.args)
	}
}

func TestRunPingsOncePerRealCommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"version sends none", []string{"version"}, nil},
		{"help sends none", []string{"help"}, nil},
		{"command help sends none", []string{"status", "--help"}, nil},
		{"unknown sends none", []string{"nope"}, nil},
		{"hook sends none", []string{"hook", "pre-write"}, nil},
		{"doctor sends one", []string{"doctor"}, []string{version}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			env := Env{Git: gitx.Exec{}, Sh: cmdx.Sh{}, Dir: t.TempDir(), Ping: func(v string) { got = append(got, v) }}
			Run(context.Background(), env, tt.args)
			assert.Equal(t, tt.want, got)
		})
	}
}
