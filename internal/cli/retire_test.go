package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

// spawnedReceiver returns a spawned session b that accepted the task "one".
func spawnedReceiver(t *testing.T) (h *harness, f *fakeExec, a, b session) {
	t.Helper()
	h, f, a, b = spawnSetup(t)
	h.mustOK(a.offer("one"))
	// The socket variable of the harness names the session whose hook runs.
	b.startSpawned(f.launches[0])
	h.mustOK(b.run("", "handoff", "accept", "one"))
	return h, f, a, b
}

func (s session) stopInput(extra map[string]any) {
	s.h.t.Helper()
	in := map[string]any{"session_id": s.id, "cwd": s.h.repo.Dir}
	for k, v := range extra {
		in[k] = v
	}
	data, err := json.Marshal(in)
	require.NoError(s.h.t, err)
	s.h.mustOK(s.hookIn(s.h.repo.Dir, "stop", string(data)))
}

func (s session) retire() result {
	s.h.t.Helper()
	return s.h.mustOK(s.h.base("retire", "--session", s.id, "--after", "0s"))
}

func TestStopStartsRetireWhenTheWorkEnded(t *testing.T) {
	t.Parallel()
	h, f, _, b := spawnedReceiver(t)

	b.stopInput(nil)
	assert.Empty(t, f.detached, "the task is open")

	h.mustOK(h.base("abandon", "one"))
	f.detached = nil
	b.stopInput(map[string]any{"background_tasks": []string{"x"}})
	b.stopInput(map[string]any{"session_crons": []string{"x"}})
	assert.Empty(t, f.detached, "it waits for its own work")
	assert.Contains(t, b.retire().out, "waits for its own work")

	b.stopInput(nil)
	require.Len(t, f.detached, 1)
	assert.Equal(t, h.repo.Dir, mustResolve(t, f.detached[0][0], h.repo.Dir))
	assert.Equal(t, []string{"retire", "--session", b.id, "--after", "2m0s"}, f.detached[0][2:])
	assert.Empty(t, f.ended)

	assert.Contains(t, b.retire().out, "ended session "+b.id)
	assert.Equal(t, []int{os.Getppid()}, f.ended)

	b.stopInput(nil)
	assert.Contains(t, b.retire().out, "already told to end")
	assert.Len(t, f.ended, 1)
}

// In a container claude can be process 1, which collab records but cannot end.
func TestClaudeAsProcessOneIsKept(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)
	b.socket = newSessionAt(t, h, b.id, ".claude-two", 1).socket
	f.procs = map[int]string{1: "0 " + f.ps}
	h.mustOK(a.offer("one"))
	b.startSpawned(f.launches[0])
	h.mustOK(b.run("", "handoff", "accept", "one"))
	b.stopInput(nil)
	records, err := filepath.Glob(filepath.Join(h.repo.Dir, ".git", "collab", "spawns", "*.json"))
	require.NoError(t, err)
	require.Len(t, records, 1)
	record, err := os.ReadFile(records[0])
	require.NoError(t, err)
	assert.Contains(t, string(record), `"started"`)

	r := h.mustOK(h.base("retire", "--session", b.id, "--after", "0s", "--idle"))

	assert.Contains(t, r.out, "the session stays: process 1 cannot be ended")
	assert.Empty(t, f.ended)
	assert.Contains(t, h.readFile(".git/collab/offers/one.json"), `"state":"accepted"`)
	assert.NotContains(t, h.base("status").out, "no tasks")
	record, err = os.ReadFile(records[0])
	require.NoError(t, err)
	assert.NotContains(t, string(record), `"retired"`)
}

// The landing removes the worktree before the last stop of the session that worked in it.
func TestStopFromARemovedWorktreeStartsRetire(t *testing.T) {
	t.Parallel()
	h, f, _, b := spawnedReceiver(t)
	b.stopInput(map[string]any{"background_tasks": []string{"x"}})
	h.mustOK(h.base("abandon", "one"))
	require.Empty(t, f.detached, "the record still waits")

	b.stopInput(map[string]any{"cwd": filepath.Join(h.repo.Dir, ".worktrees", "gone", "sub")})

	require.Len(t, f.detached, 1)
	assert.Contains(t, b.retire().out, "ended session "+b.id)
}

func TestAbandonStartsRetire(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		args []string
	}{
		{"keep the worktree", []string{"abandon", "one"}},
		{"remove the worktree", []string{"abandon", "--remove", "one"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, f, _, b := spawnedReceiver(t)
			b.stopInput(nil)
			require.Empty(t, f.detached, "the task is open")

			h.mustOK(h.base(tt.args...))

			require.Len(t, f.detached, 1)
			assert.Equal(t, []string{"retire", "--session", b.id, "--after", "2m0s"}, f.detached[0][2:])
		})
	}
}

// stopOutput runs the stop hook of s and returns what it prints.
func (s session) stopOutput() string {
	s.h.t.Helper()
	return s.h.mustOK(s.hookIn(s.h.repo.Dir, "stop", `{"session_id":"`+s.id+`","cwd":"`+s.h.repo.Dir+`"}`)).out
}

func TestIdleSessionAsksThenCloses(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnedReceiver(t)
	h.limit("{close_idle_after: 30m}")

	out := b.stopOutput()

	assert.Contains(t, out, `"decision":"block"`)
	assert.Contains(t, out, "uds:"+a.socket)
	assert.Contains(t, out, `task \"one\"`)
	assert.Empty(t, f.detached, "it asks before the wait starts")

	assert.Empty(t, b.stopOutput(), "one question for each idle period")
	require.Len(t, f.detached, 1)
	assert.Equal(t, []string{"retire", "--session", b.id, "--after", "30m0s", "--idle"}, f.detached[0][2:])

	assert.Contains(t, b.retire().out, "offered to it", "only --idle ends unfinished work")
	r := h.mustOK(h.base("retire", "--session", b.id, "--after", "0s", "--idle"))
	assert.Contains(t, r.out, "ended session "+b.id)
	assert.Len(t, f.ended, 1)
	assert.Contains(t, h.readFile(".git/collab/offers/one.json"), `"state":"lost"`)
	assert.Contains(t, h.base("status").out, "no tasks")
}

func TestAnAnswerRestartsTheIdleClose(t *testing.T) {
	t.Parallel()
	h, f, _, b := spawnedReceiver(t)
	h.limit("{close_idle_after: 30m}")
	b.stopOutput()
	b.stopOutput()
	f.during = func() { b.hook("prompt") }

	r := h.mustOK(h.base("retire", "--session", b.id, "--after", "0s", "--idle"))

	assert.Contains(t, r.out, "works")
	assert.Empty(t, f.ended)
	f.during = nil
	assert.Contains(t, b.stopOutput(), `"decision":"block"`)
}

func TestIdleSessionStaysWithoutTheSetting(t *testing.T) {
	t.Parallel()
	_, f, _, b := spawnedReceiver(t)

	assert.Empty(t, b.stopOutput())
	assert.Empty(t, f.detached)
}

func TestIdleCloseKeepsASessionWithItsOwnTask(t *testing.T) {
	t.Parallel()
	h, f, _, b := spawnedReceiver(t)
	h.limit("{close_idle_after: 30m}")
	h.mustOK(h.base("start", "two", "--scope", "pkg/two", "--owner", b.peer().Label))

	assert.Empty(t, b.stopOutput())
	r := h.mustOK(h.base("retire", "--session", b.id, "--after", "0s", "--idle"))
	assert.Contains(t, r.out, `owns task "two"`)
	assert.Empty(t, f.ended)
}

// mustResolve returns want when got and want are the same directory.
func mustResolve(t *testing.T, got, want string) string {
	t.Helper()
	gi, err := os.Stat(got)
	require.NoError(t, err)
	wi, err := os.Stat(want)
	require.NoError(t, err)
	require.True(t, os.SameFile(gi, wi), "%s is not %s", got, want)
	return want
}

func TestRetireKeepsTheSession(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(h *harness, f *fakeExec, b session)
		want  string
	}{
		{"prompt during the wait", func(_ *harness, f *fakeExec, b session) {
			f.during = func() { b.hook("prompt") }
		}, "works"},
		{"a turn during the wait", func(_ *harness, f *fakeExec, b session) {
			f.during = func() { b.hook("prompt"); b.stopInput(nil) }
		}, "in the meantime"},
		{"another start time", func(_ *harness, f *fakeExec, _ session) {
			f.started = "Mon Dec 28 10:00:00 2026"
		}, "not the one that started"},
		{"another command", func(_ *harness, f *fakeExec, _ session) { f.ps = "claude --model other" }, "not the one that started"},
		{"not claude", func(_ *harness, f *fakeExec, _ session) { f.ps = "vim" }, "not the one that started"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, f, _, b := spawnedReceiver(t)
			h.mustOK(h.base("abandon", "one"))
			b.stopInput(nil)
			tt.setup(h, f, b)

			r := b.retire()

			assert.Contains(t, r.out, tt.want)
			assert.Empty(t, f.ended)
		})
	}
}

func TestRetireKeepsASessionWithWork(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnedReceiver(t)
	b.stopInput(nil)
	assert.Contains(t, b.retire().out, "offered to it")

	h.mustOK(h.base("abandon", "one"))
	h.mustOK(h.base("start", "two", "--scope", "pkg/two", "--owner", b.peer().Label))
	assert.Contains(t, b.retire().out, `owns task "two"`)

	a.stopInput(nil)
	assert.Contains(t, a.retire().out, "collab did not start it", "a session of the user")
	assert.Contains(t, h.mustOK(h.base("retire", "--session", "zzzz9999")).out, "no record")
	assert.Equal(t, cli.ExitError, h.base("retire").code)
	assert.Empty(t, f.ended)
}

func TestSpawnedSessionWithAnExpiredOfferRetires(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)
	h.mustOK(a.offer("one"))
	for range 301 {
		h.clock.now()
	}
	b.startSpawned(f.launches[0])

	b.stopInput(nil)

	require.Len(t, f.detached, 1)
	assert.Contains(t, b.retire().out, "ended session")
	assert.Len(t, f.ended, 1)
}

func TestRetireKeepsASessionThatItsUserUses(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)
	h.mustOK(a.run("", "spawn", b.config))
	b.startSpawned(f.launches[0])

	// `collab spawn` gives no prompt, so the first one is from the user.
	b.hook("prompt")
	b.stopInput(nil)

	assert.Empty(t, f.detached)
	assert.Contains(t, b.retire().out, "its user is using it")
	assert.Empty(t, f.ended)
}

func TestRetireKeepsASessionAfterClear(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)
	h.mustOK(a.run("", "spawn", b.config))
	b.startSpawned(f.launches[0])
	cleared := b.clearSpawned(f.launches[0])
	cleared.hook("prompt")

	cleared.stopInput(nil)

	assert.Empty(t, f.detached)
	assert.Contains(t, cleared.retire().out, "its user is using it")
}

func TestRanOutThenRecoveredSessionCountsAndKeepsItsTask(t *testing.T) {
	t.Parallel()
	h, f, _, b := spawnedReceiver(t)
	delete(h.env, "REX_BLOCK")
	h.mustOK(h.base("abandon", "one"))
	b.failWith("rate_limit")
	f.detached = nil

	b = b.clearSpawned(f.launches[0])
	b.hook("prompt")
	h.mustOK(b.run("", "start", "two", "--scope", "pkg/two"))
	b.stopInput(nil)

	assert.Empty(t, f.detached)
	assert.Contains(t, b.retire().out, "it owns task")
}

func TestASpentSessionKeepsATaskThatDidNotMove(t *testing.T) {
	t.Parallel()
	h, f, _, b := spawnedReceiver(t)
	delete(h.env, "REX_BLOCK")
	h.mustOK(h.base("abandon", "one"))
	f.detached = nil
	h.mustOK(b.run("", "start", "two", "--scope", "pkg/two"))

	b.failWith("rate_limit")

	assert.Empty(t, f.detached)
	assert.Contains(t, b.retire().out, "it owns task")
}

// clearSpawned is /clear in a spawned session: a new id in the same process and environment.
func (s session) clearSpawned(launch []string) session {
	s.h.t.Helper()
	s.id = "dddd4444"
	s.h.env["COLLAB_SPAWN"] = token(s.h.t, launch)
	defer delete(s.h.env, "COLLAB_SPAWN")
	s.h.mustOK(s.hookIn(s.h.repo.Dir, "session-start",
		`{"session_id":"`+s.id+`","source":"clear","cwd":"`+s.h.repo.Dir+`"}`))
	return s
}
