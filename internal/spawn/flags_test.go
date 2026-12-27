package spawn_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/spawn"
)

const bypass = "--dangerously-skip-permissions"

func TestFlagsCopiesOnlyAllowed(t *testing.T) {
	tests := []struct {
		name, argv string
		want       []string
	}{
		{"no flags", "claude", nil},
		{"bypass", "/x/bin/claude " + bypass, []string{bypass}},
		{"allow bypass", "claude --allow-dangerously-skip-permissions", []string{"--allow-dangerously-skip-permissions"}},
		{
			"values in both forms", "claude --permission-mode plan --model=opus --effort high",
			[]string{"--permission-mode", "plan", "--model=opus", "--effort", "high"},
		},
		{"settings and dirs", "claude --settings /s.json --add-dir /a /b", []string{"--settings", "/s.json", "--add-dir", "/a", "/b"}},
		{"settings inline", `claude --settings={"a":1}`, []string{`--settings={"a":1}`}},
		{"resume and prompt", "claude --resume abc-1 --model opus fix it", []string{"--model", "opus"}},
		{"continue, print, session id", "claude -c -p --continue --print --session-id 1-2 " + bypass, []string{bypass}},
		{"unknown flag alone", "claude --verbose " + bypass, []string{bypass}},
		{"node entry point", "/x/node /x/cli.js " + bypass, []string{bypass}},
		{"prompt that names a flag", "claude explain " + bypass, nil},
		{"print prompt that names a flag", "claude -p explain " + bypass, nil},
		{"free text flag ends the parse", "claude --append-system-prompt never " + bypass, nil},
		{"double dash ends the parse", "claude -- " + bypass, nil},
		{"flag without value", "claude --model " + bypass, []string{bypass}},
		{"empty", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := spawn.Flags(strings.Fields(tt.argv))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestFlagsRefusesWhatPSCannotRecover(t *testing.T) {
	for name, argv := range map[string]string{
		"settings with a space":        "claude --settings /my dir/s.json",
		"settings= with a space":       "claude --settings=/my dir/s.json",
		"inline settings with a space": `claude --settings {"a": 1}`,
		"dir with a space":             "claude --add-dir /My Dir",
		"dir= with a space":            "claude --add-dir=/My Dir",
		"relative dir":                 "claude --add-dir ../other",
		"relative settings":            "claude --settings s.json",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := spawn.Flags(strings.Fields(argv))
			require.ErrorIs(t, err, spawn.ErrArgv)
		})
	}
}
