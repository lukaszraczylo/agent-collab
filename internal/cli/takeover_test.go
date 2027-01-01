package cli_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

const transcript = "/x/projects/p/earlier.jsonl"

// takeoverSetup returns an idle receiver b that accepted the task "one" from a and left an
// uncommitted file in its worktree. c is an account without a session.
func takeoverSetup(t *testing.T) (h *harness, f *fakeExec, a, b, c session) {
	t.Helper()
	h, f, a, b = spawnSetup(t)
	b.hook("session-start")
	h.wait()
	h.mustOK(a.offer("one"))
	h.mustOK(b.run("", "handoff", "accept", "one"))
	require.Empty(t, f.launches)
	require.NoError(t, os.WriteFile(filepath.Join(h.worktree("one"), "uncommitted.txt"), []byte("x"), fileMode))
	c = session{h: h, id: "cccc3333", config: filepath.Join(t.TempDir(), ".claude-three")}
	c.optIn().handoff().spawnOptIn()
	return h, f, a, b, c
}

func (h *harness) worktree(id string) string { return filepath.Join(h.repo.Dir, ".worktrees", id) }

func (s session) failWith(errType string) result {
	s.h.t.Helper()
	data, err := json.Marshal(map[string]string{
		"session_id": s.id, "cwd": s.h.repo.Dir, "error": errType, "transcript_path": transcript,
	})
	require.NoError(s.h.t, err)
	return s.h.mustOK(s.hookIn(s.h.repo.Dir, "stop-failure", string(data)))
}

func (s session) write(path string) string {
	s.h.t.Helper()
	data, err := json.Marshal(map[string]any{
		"session_id": s.id, "tool_name": "Write", "cwd": s.h.repo.Dir, "tool_input": map[string]string{"file_path": path},
	})
	require.NoError(s.h.t, err)
	s.h.env["CLAUDE_CODE_MESSAGING_SOCKET"] = s.socket
	return s.h.mustOK(s.h.cli(s.h.repo.Dir, string(data), "hook", "pre-write")).out
}

func TestTakeoverMovesTheTaskToAnotherAccount(t *testing.T) {
	t.Parallel()
	h, f, a, b, c := takeoverSetup(t)
	edit := filepath.Join(h.worktree("one"), "pkg", "one", "f.txt")
	assert.Empty(t, b.write(edit))

	r := b.failWith("rate_limit")

	assert.Empty(t, r.out)
	require.Len(t, f.launches, 1, r.err)
	launch := f.launches[0]
	assert.Contains(t, launch, "--focus=false", "the pane opens without a wait for its session")
	assert.Contains(t, launch, "CLAUDE_CONFIG_DIR="+a.config, "the account of the sender comes first")
	assert.Contains(t, launch, "--dangerously-skip-permissions")
	assert.Equal(t, "Run: collab handoff accept one", launch[len(launch)-1])
	assert.FileExists(t, filepath.Join(h.worktree("one"), "uncommitted.txt"))
	offer := h.readFile(".git/collab/offers/one.json")
	for _, want := range []string{`"former":["` + b.id + `"]`, "git status and git log", transcript, h.worktree("one")} {
		assert.Contains(t, offer, want)
	}

	assert.Contains(t, b.write(edit), "moved to another session")
	assert.Contains(t, b.prompt(), "Task one moved to another session")
	assert.Empty(t, a.write(edit))

	b.failWith("rate_limit")
	assert.Len(t, f.launches, 1, "a second failure moves nothing")
	assert.Contains(t, h.base("status").out, "one")
	assert.NotContains(t, offer, c.config)
}

func TestTakeoverSkipsAccountsThatRanOutAndStopsAfterTwoMoves(t *testing.T) {
	t.Parallel()
	h, f, a, b, c := takeoverSetup(t)
	b.failWith("billing_error")
	require.Len(t, f.launches, 1)

	// The new session of the sender's account takes the task and runs out too.
	next := newSessionAt(t, h, "dddd4444", ".claude-one", os.Getppid())
	next.config = a.config
	next.startSpawned(f.launches[0])
	h.mustOK(next.run("", "handoff", "accept", "one"))

	next.failWith("account_on_hold")

	require.Len(t, f.launches, 2, "a spawned session can be taken over")
	assert.Contains(t, f.launches[1], "CLAUDE_CONFIG_DIR="+c.config, "both failed accounts are out")

	third := newSessionAt(t, h, "eeee5555", ".claude-three", os.Getpid())
	third.config = c.config
	third.startSpawned(f.launches[1])
	h.mustOK(third.run("", "handoff", "accept", "one"))
	r := third.failWith("rate_limit")

	assert.Len(t, f.launches, 2)
	assert.Contains(t, r.err, "moved too often")
}

func TestTakeoverMovesAnOwnedTask(t *testing.T) {
	t.Parallel()
	h, f, _, b, _ := takeoverSetup(t)
	h.mustOK(h.base("abandon", "one"))
	h.mustOK(h.base("start", "two", "--scope", "pkg/two", "--owner", b.peer().Label))

	b.failWith("authentication_failed")

	require.Len(t, f.launches, 1)
	assert.Equal(t, "Run: collab handoff accept two", f.launches[0][len(f.launches[0])-1])
}

func TestTakeoverKeepsTodaysRelease(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(h *harness, f *fakeExec, a, b, c session)
		error string
	}{
		{"spawn not opted in", func(h *harness, _ *fakeExec, _, _, _ session) {
			h.gitIn(h.repo.Dir, "config", "--unset-all", "collab.spawn")
		}, "rate_limit"},
		{"spawn limit", func(h *harness, _ *fakeExec, a, _, c session) {
			h.limit("{max_spawned: 2}")
			h.mustOK(a.run("", "spawn", c.config))
			h.mustOK(a.run("", "spawn", c.config))
		}, "rate_limit"},
		{"no terminal", func(h *harness, _ *fakeExec, _, _, _ session) { delete(h.env, "REX_BLOCK") }, "rate_limit"},
		{"no other account", func(h *harness, _ *fakeExec, _, b, _ session) {
			h.gitIn(h.repo.Dir, "config", "--unset-all", "collab.spawn")
			b.spawnOptIn()
		}, "rate_limit"},
		{"not the claude of the session", func(_ *harness, f *fakeExec, _, _, _ session) {
			// Parent 0: in a container process 1 can be the session of the socket.
			f.procs = map[int]string{collabPID: "0 collab"}
		}, "rate_limit"},
		{"a failure that does not move work", func(*harness, *fakeExec, session, session, session) {}, "oauth_org_not_allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, f, a, b, c := takeoverSetup(t)
			tt.setup(h, f, a, b, c)
			before := len(f.launches)

			b.failWith(tt.error)

			assert.Len(t, f.launches, before)
			assert.Contains(t, a.prompt(), "Handoff one came back (lost)")
			assert.FileExists(t, filepath.Join(h.worktree("one"), "uncommitted.txt"))
		})
	}
}

func TestTakeoverLaunchFailureReleases(t *testing.T) {
	t.Parallel()
	h, f, a, b, _ := takeoverSetup(t)
	f.err = errors.New("pane boom")

	r := b.failWith("rate_limit")

	assert.Equal(t, cli.ExitOK, r.code, "the hook fails open")
	assert.Contains(t, r.err, "pane boom")
	assert.Contains(t, h.readFile(".git/collab/offers/one.json"), `"state":"lost"`)
	assert.Contains(t, a.prompt(), "Handoff one came back (lost)")
	assert.FileExists(t, filepath.Join(h.worktree("one"), "uncommitted.txt"))
}

func TestTakeoverMovesTasksStartedWithoutAnOwner(t *testing.T) {
	t.Parallel()
	h, f, _, b, _ := takeoverSetup(t)
	h.mustOK(h.base("abandon", "one"))
	h.mustOK(b.run("", "start", "two", "--scope", "pkg/two"))
	assert.Contains(t, h.base("status").out, b.peer().Label)
	h.mustOK(b.run("", "start", "three", "--scope", "pkg/three", "--owner", "someone"))

	// /clear gives the process a new id, so a new label.
	cleared := b
	cleared.id = "ffff6666"
	cleared.hook("session-start")
	cleared.failWith("rate_limit")

	require.Len(t, f.launches, 1, "the task of the explicit owner stays")
	assert.Equal(t, "Run: collab handoff accept two", f.launches[0][len(f.launches[0])-1])
}

func TestTakeoverKeepsTheOriginalBriefForAccept(t *testing.T) {
	t.Parallel()
	h, f, _, b, _ := takeoverSetup(t)
	b.failWith("rate_limit")
	require.Len(t, f.launches, 1)
	assert.NotContains(t, strings.Join(f.launches[0], " "), "xylophone")

	next := newSessionAt(t, h, "dddd4444", ".claude-one", os.Getppid())
	next.config = strings.TrimPrefix(f.launches[0][slices.IndexFunc(f.launches[0], func(a string) bool {
		return strings.HasPrefix(a, "CLAUDE_CONFIG_DIR=")
	})], "CLAUDE_CONFIG_DIR=")
	next.startSpawned(f.launches[0])
	assert.NotContains(t, next.hook("prompt").out, "xylophone")
	out := h.mustOK(next.run("", "handoff", "accept", "one")).out

	_, block, ok := strings.Cut(out, "--- brief ---\n")
	require.True(t, ok, out)
	block, _, ok = strings.Cut(block, "--- end of brief ---")
	require.True(t, ok, out)
	assert.Contains(t, block, "| Original brief of the task:\n")
	assert.Contains(t, block, "xylophone")
	for line := range strings.SplitSeq(strings.TrimSuffix(block, "\n"), "\n") {
		assert.True(t, strings.HasPrefix(line, "| "), line)
	}
}

func TestASpawnedSessionThatRanOutEndsAndFreesItsPlace(t *testing.T) {
	t.Parallel()
	h, f, a, b, c := takeoverSetup(t)
	h.limit("{max_spawned: 2}")
	b.failWith("billing_error")
	require.Len(t, f.launches, 1)
	next := newSessionAt(t, h, "dddd4444", ".claude-one", os.Getppid())
	next.config = a.config
	next.startSpawned(f.launches[0])
	h.mustOK(next.run("", "handoff", "accept", "one"))
	h.mustOK(a.run("", "spawn", c.config)) // the limit of 2 is now reached

	next.failWith("rate_limit")

	require.Len(t, f.launches, 3, "the spent session takes no place")
	require.Len(t, f.detached, 1)
	assert.Equal(t, []string{"retire", "--session", next.id, "--after", "2m0s"}, f.detached[0][2:])
	assert.Contains(t, next.retire().out, "ended session")
	assert.Equal(t, []int{os.Getppid()}, f.ended)
}

func TestASpawnedSessionThatRanOutEndsWithoutATakeover(t *testing.T) {
	t.Parallel()
	h, f, _, b := spawnedReceiver(t)
	delete(h.env, "REX_BLOCK")

	b.failWith("rate_limit")

	require.Len(t, f.detached, 1)
	assert.Contains(t, b.retire().out, "ended session")
}

func TestAFormerHolderStaysDeniedAfterClear(t *testing.T) {
	t.Parallel()
	h, _, _, b, _ := takeoverSetup(t)
	b.failWith("rate_limit")
	edit := filepath.Join(h.worktree("one"), "pkg", "one", "f.txt")

	b.id = "ffff6666"
	r := b.hook("session-start")

	assert.Contains(t, r.out, "Task one moved to another session")
	assert.Contains(t, b.write(edit), "moved to another session")
}
