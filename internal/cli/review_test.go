package cli_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

func (s session) hookWith(event string, extra map[string]any) result {
	s.h.t.Helper()
	in := map[string]any{"session_id": s.id, "cwd": s.h.repo.Dir}
	for k, v := range extra {
		in[k] = v
	}
	data, err := json.Marshal(in)
	require.NoError(s.h.t, err)
	return s.h.mustOK(s.hookIn(s.h.repo.Dir, event, string(data)))
}

func TestTakeoverLaunchFailureKeepsAnOwnedTask(t *testing.T) {
	h, f, _, b, _ := takeoverSetup(t)
	h.mustOK(h.base("abandon", "one"))
	h.mustOK(b.run("", "start", "two", "--scope", "pkg/two"))
	f.err = errors.New("pane boom")

	r := b.failWith("rate_limit")

	assert.Contains(t, r.err, "pane boom")
	assert.Contains(t, r.err, "stays with this session")
	status := h.base("status").out
	assert.Contains(t, status, "two")
	assert.Contains(t, status, b.peer().Label)
	assert.NoFileExists(t, h.offerFile("two"))
	assert.NotContains(t, b.write(filepath.Join(h.worktree("two"), "pkg", "two", "f.txt")), "deny")
}

// The move limit refuses the move, and the receiver cannot keep the task.
func TestFailedMoveDoesNotSayThatAReceiverKeepsTheTask(t *testing.T) {
	h, f, a, b, c := takeoverSetup(t)
	b.failWith("rate_limit")
	next := newSessionAt(t, h, "dddd4444", ".claude-one", os.Getppid())
	next.config = a.config
	next.startSpawned(f.launches[0])
	h.mustOK(next.run("", "handoff", "accept", "one"))
	next.failWith("account_on_hold")
	third := newSessionAt(t, h, "eeee5555", ".claude-three", os.Getpid())
	third.config = c.config
	third.startSpawned(f.launches[1])
	h.mustOK(third.run("", "handoff", "accept", "one"))

	r := third.failWith("rate_limit")

	assert.Contains(t, r.err, "moved too often")
	assert.NotContains(t, r.err, "stays with this session")
	assert.Contains(t, r.err, "goes back to its sender")
}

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

func TestPreWriteDeniesAnInputOverOneMegabyte(t *testing.T) {
	h := newCollab(t)
	h.start("one", "pkg/one")
	data, err := json.Marshal(map[string]any{
		"tool_name": "Write", "cwd": h.repo.Dir,
		"tool_input": map[string]string{"content": strings.Repeat("x", 2<<20), "file_path": filepath.Join(h.repo.Dir, "shared.txt")},
	})
	require.NoError(t, err)

	r := h.mustOK(h.cli(h.repo.Dir, string(data), "hook", "pre-write"))

	assert.Contains(t, r.out, `"deny"`)
}

// Unhandled, SIGHUP kills the test binary.
func TestLandHandlesHangup(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("SIGHUP is ignored, as under nohup, and land keeps it ignored")
	}
	h := newHarness(t, "base: main\ngates:\n  - 'kill -HUP $PPID; sleep 5'\n", map[string]string{"pkg/.keep": ""})
	h.submitWork("one", "pkg/one", map[string]string{"pkg/one/x.txt": "x\n"})
	tip := h.mainTip()

	r := h.base("land")

	assert.NotEqual(t, cli.ExitOK, r.code, r.out)
	assert.Equal(t, tip, h.mainTip())
}

func TestClearKeepsAway(t *testing.T) {
	_, a, b := twoSessions(t)
	a.hook("session-start")
	b.hook("session-start")
	a.h.mustOK(a.run("", "peers", "away"))
	require.True(t, a.peer().Away)

	a.hookWith("session-end", map[string]any{"reason": "clear"})
	a.id = "ffff6666"
	a.hookWith("session-start", map[string]any{"source": "clear"})

	assert.True(t, a.peer().Away)
}

func TestSessionEndStillRemovesTheRecord(t *testing.T) {
	_, a, _ := twoSessions(t)
	a.hook("session-start")

	a.hookWith("session-end", map[string]any{"reason": "prompt_input_exit"})

	assert.NoFileExists(t, a.record())
}

// Another Stop hook can block a stop, and the session then goes on without a new prompt.
func TestAToolCallAfterAStopMarksTheSessionBusy(t *testing.T) {
	for _, event := range []string{"pre-write", "pre-worktree"} {
		t.Run(event, func(t *testing.T) {
			h, f, _, b := spawnedReceiver(t)
			h.mustOK(h.base("abandon", "one"))
			b.stopInput(nil)
			require.False(t, b.peer().IdleSince.IsZero())

			f.during = func() {
				b.hookWith(event, map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": "make"}})
			}

			assert.Contains(t, b.retire().out, "works")
			assert.Empty(t, f.ended)
		})
	}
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
