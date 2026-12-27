package spawn_test

import (
	"strconv"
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

func TestFlagsRefusesToDropARestriction(t *testing.T) {
	for _, flag := range []string{
		"--disallowedTools", "--disallowed-tools", "--tools", "--restricted", "--safe-mode", "--bare",
		"--strict-mcp-config", "--setting-sources", "--max-budget-usd",
	} {
		for _, argv := range []string{
			"claude " + bypass + " " + flag,
			"claude " + bypass + " " + flag + "=x",
			"claude --resume abc " + bypass + " prompt " + flag + " x",
		} {
			_, err := spawn.Flags(strings.Fields(argv))
			require.ErrorIs(t, err, spawn.ErrArgv, argv)
			assert.Contains(t, err.Error(), flag, argv)
		}
	}
}

func TestFlagsRefusesWhenParsingStopsBeforeARestriction(t *testing.T) {
	for _, flag := range []string{"--permission-mode", "--settings"} {
		for _, argv := range []string{
			"claude " + bypass + " fix " + flag + " x",
			"claude " + bypass + " --allowedTools Read " + flag + " /x",
			"claude " + bypass + " -- " + flag + "=x",
		} {
			_, err := spawn.Flags(strings.Fields(argv))
			require.ErrorIs(t, err, spawn.ErrArgv, argv)
			assert.Contains(t, err.Error(), flag, argv)
		}
	}
}

func TestFlagsRefusesAPathCutAtADash(t *testing.T) {
	for _, argv := range []string{
		"claude --add-dir /work/Foo - Bar",
		"claude --add-dir=/work/Foo - Bar",
		"claude --settings /work/Foo -bar.json",
	} {
		_, err := spawn.Flags(strings.Fields(argv))
		require.ErrorIs(t, err, spawn.ErrArgv, argv)
	}
	got, err := spawn.Flags(strings.Fields("claude --add-dir /a --verbose -c --model=opus --settings /s.json --ide"))
	require.NoError(t, err)
	assert.Equal(t, []string{"--add-dir", "/a", "--model=opus", "--settings", "/s.json"}, got)
}

func TestFlagsRefusesInlineCredentials(t *testing.T) {
	for _, name := range []string{
		"CLAUDE_CODE_MESSAGING_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
	} {
		escaped := `\u00` + strconv.FormatInt(int64(name[0]), 16) + name[1:]
		for _, value := range []string{`{"env":{"` + name + `":"hunter2"}}`, `{"env":{"` + escaped + `":"hunter2"}}`} {
			for _, argv := range [][]string{{"claude", "--settings", value}, {"claude", "--settings=" + value}} {
				_, err := spawn.Flags(argv)
				require.ErrorIs(t, err, spawn.ErrArgv, argv)
				assert.NotContains(t, err.Error(), "hunter2")
			}
		}
	}
	_, err := spawn.Flags([]string{"claude", "--settings", "{hunter2}"})
	require.ErrorIs(t, err, spawn.ErrArgv, "settings that cannot be read are not copied")
}
