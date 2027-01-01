package cli_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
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

type countingGit struct {
	gitx.Runner
	calls *atomic.Int64
}

func (g countingGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	g.calls.Add(1)
	return g.Runner.Run(ctx, dir, args...)
}

// A tool call marks its session busy without a git process.
func TestHookMarkBusyStartsNoGit(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	s := newSession(t, h, "aaaa1111", ".claude-one")
	bare := filepath.Join(t.TempDir(), "bare.git")
	h.gitIn(h.repo.Dir, "clone", "--quiet", "--bare", h.repo.Dir, bare)
	h.env["CLAUDE_CODE_MESSAGING_SOCKET"] = s.socket
	empty := filepath.Join(h.repo.Dir, "empty")
	require.NoError(t, os.MkdirAll(filepath.Join(empty, ".git"), 0o750))
	var calls atomic.Int64
	h.git = countingGit{Runner: h.git, calls: &calls}
	preWrite := func(dir string) {
		t.Helper()
		data, err := json.Marshal(map[string]string{"session_id": s.id, "cwd": dir})
		require.NoError(t, err)
		r := h.mustOK(h.cli(dir, string(data), "hook", "pre-write"))
		require.Empty(t, r.err)
	}

	preWrite(h.repo.Dir)
	preWrite(t.TempDir())
	assert.Zero(t, calls.Load(), "no record")

	for dir, common := range map[string]string{
		h.repo.Dir: filepath.Join(h.repo.Dir, ".git"),
		wt:         filepath.Join(h.repo.Dir, ".git"),
		empty:      filepath.Join(h.repo.Dir, ".git"),
		bare:       bare,
	} {
		store := peers.NewStore(common)
		require.NoError(t, store.Put(peers.Peer{
			SessionID: s.id, Label: "one", Socket: s.socket, UpdatedAt: time.Now(), IdleSince: time.Now(),
		}))

		preWrite(dir)

		p, ok, err := store.Get(s.id)
		require.NoError(t, err)
		require.True(t, ok)
		assert.True(t, p.IdleSince.IsZero(), dir)
	}
	assert.Zero(t, calls.Load(), "idle record")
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

func TestHookCorruptTaskRecordDeniesWriteAndCommit(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.start("a", "pkg/a")
	record := filepath.Join(h.repo.Dir, ".git", "collab", "tasks", "bad.json")
	require.NoError(t, os.WriteFile(record, []byte("{"), fileMode))
	require.NoError(t, os.MkdirAll(filepath.Join(wt, "pkg", "a"), dirMode))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "pkg", "a", "x.go"), []byte("x\n"), fileMode))
	h.gitIn(wt, "add", "pkg/a/x.go")
	input, err := json.Marshal(map[string]any{
		"tool_name": "Write", "tool_input": map[string]string{"file_path": filepath.Join(wt, "pkg", "a", "x.go")},
	})
	require.NoError(t, err)

	write := h.cli(wt, string(input), "hook", "pre-write")
	commit := h.cli(wt, "", "check-commit")

	assert.Contains(t, write.out, `"permissionDecision":"deny"`)
	assert.Contains(t, write.out, "bad.json")
	assert.Contains(t, write.out, "collab doctor")
	assert.Equal(t, cli.ExitDenied, commit.code)
	assert.Contains(t, commit.err, "bad.json")

	h.env["COLLAB_HOOK_FAIL_OPEN"] = "1"
	write = h.cli(wt, string(input), "hook", "pre-write")
	assert.Empty(t, write.out)
	assert.Contains(t, write.err, "bad.json")
	assert.Equal(t, cli.ExitOK, h.cli(wt, "", "check-commit").code)

	delete(h.env, "COLLAB_HOOK_FAIL_OPEN")
	require.NoError(t, os.WriteFile(record, []byte(`{"id":"bad","version":99}`), fileMode))
	assert.Equal(t, cli.ExitOK, h.cli(wt, "", "check-commit").code, "a newer record format fails open")
}
