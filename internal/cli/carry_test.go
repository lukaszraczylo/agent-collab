package cli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

func TestHandoffCommandCarriesTask(t *testing.T) {
	h, a, b, _ := handoffSessions(t)
	h.mustOK(a.run("", "start", "one", "--scope", "pkg/one"))
	wip := filepath.Join(h.worktree("one"), "pkg", "one", "new.go")
	require.NoError(t, os.MkdirAll(filepath.Dir(wip), 0o750))
	require.NoError(t, os.WriteFile(wip, []byte("package one\n"), fileMode))
	preWrite := func(s session) string {
		return s.write(wip)
	}

	r := h.mustOK(a.run("", "handoff", "one"))
	assert.Contains(t, r.out, "claude-two-bbbb")
	assert.Contains(t, r.out, "do not edit")
	assert.Contains(t, preWrite(a), "moved to another session")

	r = h.mustOK(b.run("", "handoff", "accept", "one"))
	assert.Contains(t, r.out, "worktree: "+h.worktree("one")+"\nrun git status and git log main..HEAD first\n")
	assert.Contains(t, r.out, "uds:"+a.socket)
	assert.Contains(t, preWrite(a), "moved to another session")
	assert.Empty(t, preWrite(b))

	h.mustOK(b.run("", "handoff", "decline", "one"))
	assert.Empty(t, preWrite(a))
	assert.Contains(t, preWrite(b), "deny")
	assert.FileExists(t, wip)
}

func TestHandoffCommandNewTaskWithoutBrief(t *testing.T) {
	h, a, b, _ := handoffSessions(t)

	h.mustOK(a.run("", "handoff", "one", "--scope", "pkg/one"))

	out := h.mustOK(b.run("", "handoff", "accept", "one")).out
	assert.Contains(t, out, "SendMessage")
	assert.NotContains(t, out, "run git status and git log main..HEAD first")

	r := a.run("", "handoff", "one", "--scope", "pkg/one")
	assert.Equal(t, cli.ExitError, r.code)
}
