package cli_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

const rexBlock = "block:1"

// collabPID stands for the collab process of a test.
const collabPID = 1 << 30

// fakeExec answers ps and records the pane commands; it starts nothing. Unless procs says
// otherwise, collab runs directly under the claude process that names the socket in env.
type fakeExec struct {
	err      error
	env      map[string]string
	procs    map[int]string // pid to "ppid args"
	during   func()         // runs while collab waits
	ps       string         // argv of the claude process
	started  string         // start time of every process
	launches [][]string
	detached [][]string // dir, then argv
	ended    []int
}

func (f *fakeExec) Detach(dir string, argv []string) error {
	f.detached = append(f.detached, append([]string{dir}, argv...))
	return nil
}

func (f *fakeExec) Terminate(pid int) error {
	// The real Terminate refuses these ids.
	if pid <= 1 {
		return fmt.Errorf("process %d cannot be ended", pid)
	}
	f.ended = append(f.ended, pid)
	return nil
}

func (f *fakeExec) Wait(context.Context, time.Duration) error {
	if f.during != nil {
		f.during()
	}
	return nil
}

func (f *fakeExec) Output(_ context.Context, name string, args ...string) (string, error) {
	if name != "ps" {
		f.launches = append(f.launches, append([]string{name}, args...))
		return "", f.err
	}
	pid, err := strconv.Atoi(args[len(args)-1])
	if err != nil {
		return "", err
	}
	if slices.Contains(args, "lstart=") {
		return cmp.Or(f.started, "Sun Dec 27 10:00:00 2026") + "\n", nil
	}
	if line, ok := f.procs[pid]; ok {
		return line + "\n", nil
	}
	socket := strings.TrimSuffix(filepath.Base(f.env["CLAUDE_CODE_MESSAGING_SOCKET"]), ".sock")
	switch {
	case pid == collabPID:
		return socket + " collab\n", nil
	case strconv.Itoa(pid) == socket:
		return "    1 " + cmp.Or(f.ps, "claude") + "\n", nil
	}
	return "", errors.New("no such process")
}

func (s session) spawnOptIn() session {
	s.h.gitIn(s.h.repo.Dir, "config", "--add", "collab.spawn", s.config)
	return s
}

// spawnSetup records one busy sender and returns a second account that has no session.
func spawnSetup(t *testing.T) (h *harness, f *fakeExec, a, b session) {
	t.Helper()
	h, a, b = twoSessions(t)
	a.handoff().spawnOptIn().hook("session-start")
	// Another live pid, so the spawned session is another process than its sender.
	b = newSessionAt(t, h, b.id, ".claude-two", os.Getppid()).optIn().handoff().spawnOptIn()
	f = &fakeExec{env: h.env, ps: "/x/claude --dangerously-skip-permissions --model opus"}
	h.exec = f
	h.env["REX_BLOCK"] = rexBlock
	return h, f, a, b
}

// token returns the spawn token of a launch.
func token(t *testing.T, launch []string) string {
	t.Helper()
	for _, a := range launch {
		if v, ok := strings.CutPrefix(a, "COLLAB_SPAWN="); ok {
			return v
		}
	}
	require.Fail(t, "no token", "%v", launch)
	return ""
}

// startSpawned runs the session-start hook of the session that launch started.
func (s session) startSpawned(launch []string) {
	s.h.t.Helper()
	s.h.env["COLLAB_SPAWN"] = token(s.h.t, launch)
	defer delete(s.h.env, "COLLAB_SPAWN")
	s.hook("session-start")
}

func (h *harness) offerFile(id string) string {
	return filepath.Join(h.repo.Dir, ".git", "collab", "offers", id+".json")
}

func TestHandoffSpawnsWhenNoPeerIsIdle(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)

	r := h.mustOK(a.offer("one"))

	assert.Contains(t, r.out, "new session")
	require.Len(t, f.launches, 1)
	launch := f.launches[0]
	assert.Equal(t, []string{"rex", "split", "-b", rexBlock, "--split=right", "--focus=false", "--cwd"}, launch[:7])
	assert.Equal(t, []string{"--", "env"}, launch[8:10])
	assert.Contains(t, launch, "CLAUDE_CONFIG_DIR="+b.config)
	assert.Equal(t, []string{
		"claude", "--dangerously-skip-permissions", "--model", "opus", "--", "Run: collab handoff accept one",
	}, launch[slices.Index(launch, "claude"):])
	assert.NotContains(t, strings.Join(launch, " "), "xylophone")

	b.startSpawned(launch)
	assert.True(t, b.peer().Spawned)
	h.mustOK(b.run("", "handoff", "accept", "one"))

	for _, event := range []string{"prompt", "stop", "session-start"} {
		b.hook(event)
		assert.True(t, b.peer().Spawned, event)
	}
	cleared := b
	cleared.id = "dddd4444"
	cleared.startSpawned(launch)
	assert.True(t, cleared.peer().Spawned, "a /clear keeps the mark")
}

func TestSpawnedSessionCannotSpawnOrHandOffAgain(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)
	h.mustOK(a.offer("one"))
	b.startSpawned(f.launches[0])

	for _, args := range [][]string{
		{"spawn", a.config},
		{"handoff", "two", "--scope", "pkg/two", "--brief", "-"},
	} {
		r := b.run(secretBrief, args...)
		assert.Equal(t, cli.ExitError, r.code, args)
		assert.Contains(t, r.err, "collab started this session", args)
	}
	h.env["COLLAB_SPAWN"] = "anything"
	r := a.run("", "spawn", b.config)
	assert.Contains(t, r.err, "collab started this session", "the variable alone refuses")
	assert.Len(t, f.launches, 1)
}

func TestHandoffSpawnRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(h *harness, f *fakeExec)
		want  string
	}{
		{"no terminal", func(h *harness, _ *fakeExec) { delete(h.env, "REX_BLOCK") }, "Rex or tmux"},
		{"value with a space", func(_ *harness, f *fakeExec) { f.ps = "claude --add-dir /My Dir" }, "--add-dir"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, f, a, _ := spawnSetup(t)
			tt.setup(h, f)

			r := a.offer("one")

			assert.Equal(t, cli.ExitError, r.code)
			assert.Contains(t, r.err, "no peer can take a handoff")
			assert.Contains(t, r.err, tt.want)
			assert.Contains(t, r.err, "do the work yourself")
			assert.Empty(t, f.launches)
			assert.NoFileExists(t, h.offerFile("one"))
			assert.NoDirExists(t, filepath.Join(h.repo.Dir, ".worktrees", "one"))
		})
	}
}

func TestHandoffWithoutSpawnOptInKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	h, a, _ := twoSessions(t)
	a.handoff().hook("session-start")
	f := &fakeExec{env: h.env}
	h.exec = f
	h.env["TMUX"] = "x"

	r := a.offer("one")

	assert.Equal(t, "collab: no peer can take a handoff; do the work yourself in this session\n", r.err)
	assert.Empty(t, f.launches)
}

func TestHandoffSpawnLaunchFailureReleases(t *testing.T) {
	t.Parallel()
	h, f, a, _ := spawnSetup(t)
	f.err = errors.New("pane boom")

	r := a.offer("one")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "pane boom")
	assert.Contains(t, h.readFile(".git/collab/offers/one.json"), `"state":"lost"`)
	assert.Contains(t, h.base("status").out, "no tasks")
}

func TestSpawnCommand(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)
	h.limit("{max_spawned: 2}")

	h.mustOK(a.run("", "spawn", b.config))

	require.Len(t, f.launches, 1)
	assert.Equal(t, "opus", f.launches[0][len(f.launches[0])-1], "no prompt")
	b.startSpawned(f.launches[0])
	assert.True(t, b.peer().Spawned)

	h.mustOK(a.run("", "spawn", b.config))
	r := a.run("", "spawn", b.config)
	assert.Contains(t, r.err, "spawn limit reached")
	assert.Len(t, f.launches, 2)

	r = a.run("", "spawn", t.TempDir())
	assert.Contains(t, r.err, "collab.spawn")
	r = a.run("", "spawn")
	assert.Equal(t, cli.ExitError, r.code)
}

func TestSpawnAndHandoffNeedTheCallersClaudeProcess(t *testing.T) {
	t.Parallel()
	socketPID := os.Getpid()
	for name, procs := range map[string]map[int]string{
		"socket of another session": {collabPID: "4000 zsh", 4000: "1 claude --dangerously-skip-permissions"},
		"ancestor is not claude":    {socketPID: "1 /bin/zsh -c claude"},
		"collab is the socket pid":  {collabPID: "1 collab"},
		// The socket variable names the outer claude, which has fewer restrictions.
		"claude inside the claude of the socket": {
			collabPID: "4001 collab",
			4001:      "4000 /bin/zsh -c x",
			4000:      strconv.Itoa(socketPID) + " claude -p --disallowedTools Bash",
			socketPID: "1 claude --dangerously-skip-permissions",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, f, a, b := spawnSetup(t)
			f.procs = procs
			b.hook("session-start")
			h.wait()

			for _, args := range [][]string{
				{"spawn", b.config},
				{"handoff", "one", "--scope", "pkg/one", "--brief", "-"},
			} {
				r := a.run(secretBrief, args...)
				assert.Equal(t, cli.ExitError, r.code, args)
				assert.Contains(t, r.err, "claude process", args)
			}
			assert.Empty(t, f.launches)
			assert.NoFileExists(t, h.offerFile("one"))
		})
	}
}

func TestSpawnAcceptsTheClaudeProcessUnderShells(t *testing.T) {
	t.Parallel()
	for _, argv := range []string{
		"claude", "/x/.local/share/claude/versions/2.1.0 --model opus", "node /x/claude/cli.js",
	} {
		h, f, a, b := spawnSetup(t)
		shell := collabPID + 1
		f.procs = map[int]string{
			collabPID:   strconv.Itoa(shell) + " collab",
			shell:       strconv.Itoa(os.Getpid()) + " /bin/zsh -c x",
			os.Getpid(): "1 " + argv,
		}

		h.mustOK(a.run("", "spawn", b.config))

		assert.Len(t, f.launches, 1, argv)
	}
}

func TestSpawnedMarkFollowsTheProcess(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)
	h.mustOK(a.offer("one"))
	b.startSpawned(f.launches[0])
	p := b.peer()
	p.Spawned = false
	data, err := json.Marshal(p)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(b.record(), data, fileMode))

	r := b.run("", "spawn", a.config)
	assert.Contains(t, r.err, "collab started this session", "the record lost its mark")

	f.procs = map[int]string{os.Getpid(): strconv.Itoa(os.Getppid()) + " claude", os.Getppid(): "1 claude"}
	r = a.run("", "spawn", b.config)
	assert.Contains(t, r.err, "collab started this session", "a claude started inside a spawned one")
	assert.Len(t, f.launches, 1)
}

func TestPeerHookRecordsWithoutAnAbsoluteAccount(t *testing.T) {
	t.Parallel()
	_, a, _ := twoSessions(t)
	a.config = ""

	a.h.env["CLAUDE_CODE_MESSAGING_SOCKET"] = a.socket
	a.h.env["CLAUDE_CONFIG_DIR"] = "relative/.claude-one"
	a.h.gitIn(a.h.repo.Dir, "config", "--add", "collab.peers", "relative/.claude-one")
	a.h.mustOK(a.h.cli(a.h.repo.Dir, a.input(a.h.repo.Dir, ""), "hook", "session-start"))

	assert.Empty(t, a.peer().Account)
}
