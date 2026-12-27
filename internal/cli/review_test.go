package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

func TestASpawnedSessionStaysWhileItsTaskIsQueued(t *testing.T) {
	h, f, _, b := spawnedReceiver(t)
	wt := h.worktree("one")
	h.commitIn(wt, "work", map[string]string{"pkg/one/x.txt": "x\n"})
	h.mustOK(b.run("", "submit", "one"))

	b.stopInput(nil)
	assert.Empty(t, f.detached, "a queued task can come back")
	assert.Contains(t, b.retire().out, `task "one"`)

	h.env["CLAUDE_CODE_MESSAGING_SOCKET"] = ""
	h.mustOK(h.base("land"))

	require.Len(t, f.detached, 1, "the landing ends its work")
	// The fake ps names the process of this socket.
	h.env["CLAUDE_CODE_MESSAGING_SOCKET"] = b.socket
	assert.Equal(t, []string{"retire", "--session", b.id, "--after", "2m0s"}, f.detached[0][2:])
	assert.Contains(t, b.retire().out, "ended session")
}

func TestFormerHolderCannotSync(t *testing.T) {
	h, a, b, _ := handoffSessions(t)
	h.mustOK(a.run("", "start", "one", "--scope", "pkg/one"))
	h.mustOK(a.run("", "handoff", "one"))
	h.mustOK(b.run("", "handoff", "accept", "one"))

	r := a.run("", "sync", "one")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "moved to another session")
}
