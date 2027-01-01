package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

func TestHookPreWriteNotebook(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	data, err := json.Marshal(map[string]any{
		"tool_name":  "NotebookEdit",
		"tool_input": map[string]string{"notebook_path": filepath.Join(wt, "pkg", "b", "x.ipynb")},
	})
	require.NoError(t, err)

	r := h.cli(wt, string(data), "hook", "pre-write")

	assert.Equal(t, cli.ExitOK, r.code, r.err)
	assert.Contains(t, r.out, `"permissionDecision":"deny"`)
	assert.Contains(t, r.out, "pkg/b/x.ipynb")
}

func TestExampleSettingsGuardNotebookEdit(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../examples/hooks/claude-settings.json")
	require.NoError(t, err)
	var settings struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	require.NoError(t, json.Unmarshal(data, &settings))
	require.NotEmpty(t, settings.Hooks["PreToolUse"])
	guard := settings.Hooks["PreToolUse"][0]
	require.Contains(t, guard.Hooks[0].Command, "hook pre-write")
	assert.Regexp(t, regexp.MustCompile("^(?:"+guard.Matcher+")$"), "NotebookEdit")
}
