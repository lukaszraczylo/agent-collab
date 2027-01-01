package cli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	stopOrder = "collab handoff one withdrawn: stop work on it now, do not edit or commit in its worktree, " +
		"and reply when you stopped"
	stopReason = `task \"one\" was withdrawn from its session. Stop work on it`
)

// terminal runs a command outside any session.
func (h *harness) terminal(args ...string) result {
	h.t.Helper()
	h.env["CLAUDE_CODE_MESSAGING_SOCKET"] = ""
	return h.base(args...)
}

// preWrite runs the editor guard for a file from the base checkout.
func (h *harness) preWrite(path string) result {
	h.t.Helper()
	return h.mustOK(h.cli(h.repo.Dir, hookInput(path), "hook", "pre-write"))
}

func (h *harness) worktreeFile(id string) string {
	return filepath.Join(h.repo.Dir, ".worktrees", id, "pkg", id, "new.go")
}

func accepted(t *testing.T) (h *harness, a, b, c session) {
	t.Helper()
	h, a, b, c = handoffSessions(t)
	h.mustOK(a.offer("one"))
	h.mustOK(b.run("", "handoff", "accept", "one"))
	return h, a, b, c
}

func TestAbandonOrdersTheReceiverToStop(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"abandon": {"abandon", "one"},
		"remove":  {"abandon", "--remove", "one"},
	} {
		for _, caller := range []string{"sender", "other", "terminal"} {
			t.Run(name+"/"+caller, func(t *testing.T) {
				h, a, b, c := accepted(t)
				var r result
				switch caller {
				case "sender":
					r = a.run("", args...)
				case "other":
					r = c.run("", args...)
				default:
					r = h.terminal(args...)
				}
				h.mustOK(r)

				assert.Contains(t, r.out, "session claude-two-bbbb")
				assert.Contains(t, r.out, "send this to uds:"+b.socket+" with SendMessage")
				assert.Contains(t, r.out, "\n"+stopOrder+"\n")

				assert.Contains(t, b.prompt(), "Task one was withdrawn from you. Stop work on it and do not edit its worktree.")
				assert.NotContains(t, a.output("prompt", new([]string)), "came back")

				denied := h.preWrite(h.worktreeFile("one"))
				assert.Contains(t, denied.out, `"permissionDecision":"deny"`)
				assert.Contains(t, denied.out, stopReason)
			})
		}
	}
}

func TestAbandonNamesAReceiverWithoutRecord(t *testing.T) {
	t.Parallel()
	h, a, b, _ := accepted(t)
	b.hook("session-end")

	r := h.mustOK(a.run("", "abandon", "one"))

	// session-end alone leaves the offer open until a reap, so abandon still withdraws it.
	assert.Contains(t, r.out, "session claude-two-bbbb")
	assert.Contains(t, r.out, "no record")
	assert.NotContains(t, r.out, "uds:")
	assert.Contains(t, r.out, "\n"+stopOrder+"\n")
}

func TestAbandonByTheReceiverStaysQuiet(t *testing.T) {
	t.Parallel()
	h, _, b, _ := accepted(t)

	r := h.mustOK(b.run("", "abandon", "one"))

	assert.NotContains(t, r.out, "withdrawn")
	assert.NotContains(t, b.output("prompt", new([]string)), "withdrawn")
	assert.Empty(t, h.preWrite(h.worktreeFile("one")).out)
}

func TestPreWriteDeniesReleasedWorktreesOnly(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		release func(h *harness, b session)
		deny    bool
	}{
		"open offer": {release: func(*harness, session) {}},
		"declined":   {release: func(h *harness, b session) { h.mustOK(b.run("", "handoff", "decline", "one")) }},
		"lost": {deny: true, release: func(h *harness, b session) {
			b.fail("rate_limit")
			h.mustOK(h.base("status"))
		}},
		"expired": {deny: true, release: func(h *harness, _ session) {
			h.clock.n.Add(301)
			h.mustOK(h.base("status"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h, a, b, _ := handoffSessions(t)
			h.mustOK(a.offer("one"))
			h.mustOK(h.base("start", "mine", "--scope", "pkg/mine"))
			tc.release(h, b)

			assert.Equal(t, tc.deny, h.preWrite(h.worktreeFile("one")).out != "")
			assert.Empty(t, h.preWrite(h.worktreeFile("mine")).out, "another worktree")
			assert.Empty(t, h.preWrite(filepath.Join(h.repo.Dir, ".worktrees", "one-more", "x.go")).out)
		})
	}
}

// A new task that reuses the id after removal has a worktree at the same path.
func TestPreWriteAllowsAReusedID(t *testing.T) {
	t.Parallel()
	h, _, _, _ := accepted(t)
	h.mustOK(h.terminal("abandon", "--remove", "one"))
	require.NotEmpty(t, h.preWrite(h.worktreeFile("one")).out)

	h.mustOK(h.base("start", "one", "--scope", "pkg/one"))

	assert.Empty(t, h.preWrite(h.worktreeFile("one")).out)
}

// The receiver starts its own task with the released id and abandons it. The old offer must not count.
func TestPreWriteAllowsAReusedIDOfTheSameOwner(t *testing.T) {
	t.Parallel()
	h, _, b, _ := accepted(t)
	h.mustOK(h.terminal("abandon", "--remove", "one"))
	h.mustOK(b.run("", "start", "one", "--scope", "pkg/one", "--owner", "claude-two-bbbb"))

	h.mustOK(b.run("", "abandon", "one"))

	assert.Empty(t, h.preWrite(h.worktreeFile("one")).out)
}

func TestAbandonByTheReceiverWithAnUnreadableRecordStaysQuiet(t *testing.T) {
	t.Parallel()
	h, _, b, _ := accepted(t)
	require.NoError(t, os.WriteFile(b.record(), []byte("{"), fileMode))

	r := h.mustOK(b.run("", "abandon", "one"))

	assert.NotContains(t, r.out, "withdrawn")
}

// A broken record of another task must not turn the denial off.
func TestPreWriteReadsOnlyTheTaskOfThePath(t *testing.T) {
	t.Parallel()
	h, _, _, _ := accepted(t)
	h.mustOK(h.terminal("abandon", "one"))
	other := filepath.Join(h.repo.Dir, ".git", "collab", "tasks", "aaa.json")
	require.NoError(t, os.WriteFile(other, []byte("{"), fileMode))

	assert.Contains(t, h.preWrite(h.worktreeFile("one")).out, stopReason)
}

func TestPreWriteFailsOpenOnABrokenOffer(t *testing.T) {
	t.Parallel()
	h, _, _, _ := accepted(t)
	h.mustOK(h.terminal("abandon", "one"))
	offer := filepath.Join(h.repo.Dir, ".git", "collab", "offers", "one.json")
	require.NoError(t, os.WriteFile(offer, []byte("{"), fileMode))

	r := h.preWrite(h.worktreeFile("one"))

	assert.Empty(t, r.out)
	assert.Regexp(t, `^collab: warning: [^\n]+one.json[^\n]+\n$`, r.err)
}
