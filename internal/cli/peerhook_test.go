package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
)

type session struct {
	h                  *harness
	id, config, socket string
}

// newSession listens on a socket named after this process, so the store sees the session as running.
func newSession(t *testing.T, h *harness, id, account string) session {
	t.Helper()
	return newSessionAt(t, h, id, account, os.Getpid())
}

// newSessionAt names the socket after pid, which must run.
func newSessionAt(t *testing.T, h *harness, id, account string, pid int) session {
	t.Helper()
	// A unix socket path has a short length limit, which t.TempDir can exceed.
	dir, err := os.MkdirTemp("/tmp", "peer")
	require.NoError(t, err)
	socket := filepath.Join(dir, strconv.Itoa(pid)+".sock")
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, l.Close())
		assert.NoError(t, os.RemoveAll(dir))
	})
	return session{h: h, id: id, config: filepath.Join(t.TempDir(), account), socket: socket}
}

func (s session) optIn() session {
	s.h.gitIn(s.h.repo.Dir, "config", "--add", "collab.peers", s.config)
	return s
}

// hookIn runs a peer hook for the session from dir with the given raw stdin.
func (s session) hookIn(dir, event, stdin string) result {
	s.h.t.Helper()
	s.h.env["CLAUDE_CODE_MESSAGING_SOCKET"] = s.socket
	s.h.env["CLAUDE_CONFIG_DIR"] = s.config
	return s.h.cli(dir, stdin, "hook", event)
}

func (s session) input(cwd, errType string) string {
	s.h.t.Helper()
	data, err := json.Marshal(map[string]string{"session_id": s.id, "cwd": cwd, "error": errType})
	require.NoError(s.h.t, err)
	return string(data)
}

func (s session) hook(event string) result {
	s.h.t.Helper()
	return s.h.mustOK(s.hookIn(s.h.repo.Dir, event, s.input(s.h.repo.Dir, "")))
}

func (s session) fail(errType string) {
	s.h.t.Helper()
	r := s.h.mustOK(s.hookIn(s.h.repo.Dir, "stop-failure", s.input(s.h.repo.Dir, errType)))
	assert.Empty(s.h.t, r.out)
}

// context returns the additional context of a hook that printed one for the named event.
func (s session) context(event, name string) string {
	s.h.t.Helper()
	r := s.hook(event)
	var got struct {
		HookSpecificOutput map[string]string `json:"hookSpecificOutput"`
	}
	require.NoError(s.h.t, json.Unmarshal([]byte(r.out), &got), "stdout: %q\nstderr: %s", r.out, r.err)
	assert.Equal(s.h.t, name, got.HookSpecificOutput["hookEventName"])
	return got.HookSpecificOutput["additionalContext"]
}

func (s session) start() string {
	s.h.t.Helper()
	return s.context("session-start", "SessionStart")
}

func (s session) prompt() string {
	s.h.t.Helper()
	return s.context("prompt", "UserPromptSubmit")
}

func (s session) record() string {
	return filepath.Join(s.h.repo.Dir, ".git", "collab", "peers", s.id+".json")
}

func twoSessions(t *testing.T) (h *harness, a, b session) {
	t.Helper()
	h = newCollab(t)
	a = newSession(t, h, "aaaa1111", ".claude-one").optIn()
	b = newSession(t, h, "bbbb2222", ".claude-two").optIn()
	return h, a, b
}

func TestPeerHookSecondSessionSeesFirst(t *testing.T) {
	t.Parallel()
	_, a, b := twoSessions(t)
	r := a.hook("session-start")
	assert.Empty(t, r.out, "no peers yet")

	got := b.start()
	assert.Contains(t, got, "you are claude-two-bbbb")
	assert.Contains(t, got, "claude-one-aaaa at uds:"+a.socket)
	assert.NotContains(t, got, b.socket)
	assert.Empty(t, b.hook("prompt").out, "session-start already gave this context")
}

func TestPeerHookThreeAccounts(t *testing.T) {
	t.Parallel()
	h, a, b := twoSessions(t)
	c := newSession(t, h, "cccc3333", ".claude-three").optIn()
	a.hook("session-start")
	b.hook("session-start")

	third := c.start()
	assert.Contains(t, third, a.socket)
	assert.Contains(t, third, b.socket)

	first := a.prompt()
	assert.Contains(t, first, b.socket)
	assert.Contains(t, first, c.socket)

	assert.Empty(t, c.hook("session-end").out)
	left := a.prompt()
	assert.Contains(t, left, b.socket)
	assert.NotContains(t, left, c.socket)
}

func TestPeerHookNotOptedIn(t *testing.T) {
	t.Parallel()
	t.Run("account not listed", func(t *testing.T) {
		h := newCollab(t)
		a := newSession(t, h, "aaaa1111", ".claude-one")
		for _, event := range []string{"session-start", "prompt", "stop", "session-end", "stop-failure"} {
			r := a.hook(event)
			assert.Empty(t, r.out, event)
			assert.Empty(t, r.err, event)
		}
		assert.NoDirExists(t, filepath.Dir(a.record()))
	})
	t.Run("collab not enabled", func(t *testing.T) {
		h := newHarness(t, "", nil)
		a := newSession(t, h, "aaaa1111", ".claude-one").optIn()
		r := a.hook("session-start")
		assert.Empty(t, r.out)
		assert.Empty(t, r.err)
		assert.NoDirExists(t, filepath.Dir(a.record()))
	})
	t.Run("no messaging socket", func(t *testing.T) {
		h := newCollab(t)
		a := newSession(t, h, "aaaa1111", ".claude-one").optIn()
		a.socket = ""
		for _, event := range []string{"session-start", "prompt"} {
			r := a.hook(event)
			assert.Empty(t, r.out, event)
			assert.Empty(t, r.err, event)
		}
		assert.NoFileExists(t, a.record())
	})
}

func TestPeerHookReadsConfigFromBase(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		baseCfg, branchCfg string
		enabled, warns     bool
	}{
		"only the checked-out branch holds the file": {branchCfg: configYAML},
		"the named base does not exist":              {branchCfg: "base: nowhere\n", warns: true},
		"the base holds the file":                    {baseCfg: configYAML, enabled: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, tc.baseCfg, nil)
			h.gitIn(h.repo.Dir, "checkout", "-b", "feature")
			if tc.branchCfg != "" {
				h.commitIn(h.repo.Dir, "add config", map[string]string{".collab.yaml": tc.branchCfg})
			}
			a := newSession(t, h, "aaaa1111", ".claude-one").optIn()
			b := newSession(t, h, "bbbb2222", ".claude-two").optIn()
			a.hook("session-start")
			if tc.enabled {
				assert.Contains(t, b.start(), a.socket)
				return
			}
			r := b.hook("session-start")
			assert.Empty(t, r.out)
			assert.Equal(t, tc.warns, r.err != "", r.err)
			assert.NoDirExists(t, filepath.Dir(a.record()))
		})
	}
}

const noPeers = "collab: no other session is active. The earlier peer list is void. " +
	"Claims of a departed session can remain: check `collab status`."

func TestPeerHookPromptOnlyOnChange(t *testing.T) {
	t.Parallel()
	h, a, b := twoSessions(t)
	a.hook("session-start")
	b.hook("session-start")

	assert.Contains(t, a.prompt(), b.socket)
	assert.Empty(t, a.hook("prompt").out)

	h.start("t1", "pkg/a")
	assert.Contains(t, a.prompt(), "- t1 ")

	h.mustOK(h.base("abandon", "t1"))
	assert.NotContains(t, a.prompt(), "t1", "an abandoned task claims nothing")

	b.hook("session-end")
	assert.Equal(t, noPeers, a.prompt())
	assert.Empty(t, a.hook("prompt").out, "the list is voided once")
	b.hook("session-start")
	assert.Contains(t, a.prompt(), b.socket, "a peer that returns is announced again")

	assert.Contains(t, a.start(), b.socket, "session-start prints unchanged context too")

	b.hook("session-end")
	assert.Equal(t, noPeers, a.start(), "a compacted session still holds the old list")
	assert.Empty(t, a.hook("prompt").out)
	assert.Empty(t, a.hook("session-start").out, "the list is voided once")

	b.hook("session-start")
	a.hook("prompt")
	a.hook("session-end")
	b.hook("session-end")
	assert.Empty(t, a.hook("session-start").out, "a session without a record has no list to void")
}

func TestPeerHookSessionStartRepairsRecord(t *testing.T) {
	t.Parallel()
	_, a, b := twoSessions(t)
	b.hook("session-start")
	require.NoError(t, os.WriteFile(a.record(), []byte("{"), fileMode))

	r := a.hook("session-start")
	assert.Contains(t, r.out, b.socket)
	assert.Regexp(t, `^collab: warning: [^\n]+\n$`, r.err)
	assert.Empty(t, a.hook("prompt").err, "the record is valid again")
}

func TestPeerHookStopFailureMarks(t *testing.T) {
	t.Parallel()
	_, a, b := twoSessions(t)
	a.hook("session-start")
	b.hook("session-start")

	for _, errType := range []string{"rate_limit", "billing_error", "authentication_failed", "account_on_hold"} {
		a.fail(errType)
		assert.Contains(t, b.prompt(), "(unavailable: "+errType+")")
		assert.Empty(t, a.hook("stop").out)
		assert.NotContains(t, b.prompt(), "unavailable")
	}

	a.fail("server_error")
	assert.Empty(t, b.hook("prompt").out)

	a.fail("rate_limit")
	assert.Contains(t, b.start(), "(unavailable: rate_limit)")
	assert.NotContains(t, a.start(), "unavailable")
	assert.NotContains(t, b.start(), "unavailable", "session-start clears the mark")
}

func TestPeerHookSessionEndRemoves(t *testing.T) {
	t.Parallel()
	h, a, b := twoSessions(t)
	a.hook("session-start")
	b.hook("session-start")
	require.FileExists(t, a.record())

	// An entry must be able to leave after the opt-in is withdrawn.
	h.gitIn(h.repo.Dir, "config", "--unset-all", "collab.peers")
	r := a.hook("session-end")
	assert.Empty(t, r.out)
	assert.Empty(t, r.err)
	assert.NoFileExists(t, a.record())
}

func TestPeerHookFailsOpen(t *testing.T) {
	t.Parallel()
	events := []string{"session-start", "prompt", "stop", "session-end", "stop-failure"}
	check := func(t *testing.T, r result, warns bool) {
		t.Helper()
		assert.Equal(t, cli.ExitOK, r.code)
		assert.Empty(t, r.out)
		if warns {
			assert.Regexp(t, `^collab: warning: [^\n]+\n$`, r.err)
		} else {
			assert.Empty(t, r.err)
		}
	}

	t.Run("non-repo dir", func(t *testing.T) {
		h := newCollab(t)
		a := newSession(t, h, "aaaa1111", ".claude-one").optIn()
		dir := t.TempDir()
		for _, event := range events {
			check(t, a.hookIn(dir, event, a.input(dir, "rate_limit")), false)
		}
	})
	t.Run("bad JSON", func(t *testing.T) {
		h := newCollab(t)
		a := newSession(t, h, "aaaa1111", ".claude-one").optIn()
		for _, event := range events {
			check(t, a.hookIn(h.repo.Dir, event, "{"), false)
		}
	})
	t.Run("peers path is a regular file", func(t *testing.T) {
		h := newCollab(t)
		a := newSession(t, h, "aaaa1111", ".claude-one").optIn()
		dir := filepath.Dir(a.record())
		require.NoError(t, os.MkdirAll(filepath.Dir(dir), dirMode))
		require.NoError(t, os.WriteFile(dir, nil, fileMode))
		for _, event := range events {
			check(t, a.hookIn(h.repo.Dir, event, a.input(h.repo.Dir, "rate_limit")), true)
		}
	})
	t.Run("corrupt own record", func(t *testing.T) {
		h := newCollab(t)
		a := newSession(t, h, "aaaa1111", ".claude-one").optIn()
		require.NoError(t, os.MkdirAll(filepath.Dir(a.record()), dirMode))
		require.NoError(t, os.WriteFile(a.record(), []byte("{"), fileMode))
		for _, event := range []string{"prompt", "stop", "stop-failure"} {
			check(t, a.hookIn(h.repo.Dir, event, a.input(h.repo.Dir, "rate_limit")), true)
		}
	})
}

func (s session) handoff() session {
	s.h.gitIn(s.h.repo.Dir, "config", "--add", "collab.handoff", s.config)
	return s
}

func (s session) peer() peers.Peer {
	s.h.t.Helper()
	data, err := os.ReadFile(s.record())
	require.NoError(s.h.t, err)
	var p peers.Peer
	require.NoError(s.h.t, json.Unmarshal(data, &p))
	return p
}

// stopWith runs the stop hook with background_tasks holding n entries.
func (s session) stopWith(n int) {
	s.h.t.Helper()
	data, err := json.Marshal(map[string]any{"session_id": s.id, "cwd": s.h.repo.Dir, "background_tasks": make([]struct{}, n)})
	require.NoError(s.h.t, err)
	r := s.h.mustOK(s.hookIn(s.h.repo.Dir, "stop", string(data)))
	assert.Empty(s.h.t, r.out)
	assert.Empty(s.h.t, r.err)
}

func TestPeerHookIdleState(t *testing.T) {
	t.Parallel()
	_, a, _ := twoSessions(t)
	a.handoff().hook("session-start")
	assert.False(t, a.peer().IdleSince.IsZero(), "a new session is idle")
	assert.True(t, a.peer().Handoff)

	a.hook("prompt")
	assert.True(t, a.peer().IdleSince.IsZero(), "a prompt makes it busy")

	a.hook("stop")
	first := a.peer().IdleSince
	assert.False(t, first.IsZero(), "stop without background_tasks")

	a.stopWith(1)
	assert.True(t, a.peer().IdleSince.IsZero(), "a background task keeps it busy")

	a.stopWith(0)
	assert.True(t, a.peer().IdleSince.After(first), "empty background_tasks")
}

func TestPeerHookLargePrompt(t *testing.T) {
	t.Parallel()
	_, a, _ := twoSessions(t)
	a.hook("session-start")
	require.False(t, a.peer().IdleSince.IsZero())
	data, err := json.Marshal(map[string]string{
		"session_id": a.id, "cwd": a.h.repo.Dir, "prompt": strings.Repeat("x", 2<<20),
	})
	require.NoError(t, err)

	a.h.mustOK(a.hookIn(a.h.repo.Dir, "prompt", string(data)))

	assert.True(t, a.peer().IdleSince.IsZero())
}

func TestPeerHookRefreshesHandoff(t *testing.T) {
	t.Parallel()
	h, a, _ := twoSessions(t)
	a.hook("session-start")
	assert.False(t, a.peer().Handoff, "off by default")

	for _, event := range []string{"prompt", "stop", "session-start"} {
		a.handoff().hook(event)
		assert.True(t, a.peer().Handoff, event)
		h.gitIn(h.repo.Dir, "config", "--unset-all", "collab.handoff")
		a.hook(event)
		assert.False(t, a.peer().Handoff, event)
	}

	a.handoff().fail("rate_limit")
	assert.True(t, a.peer().Handoff)
	h.gitIn(h.repo.Dir, "config", "--unset-all", "collab.handoff")
	a.fail("rate_limit")
	assert.False(t, a.peer().Handoff, "an unchanged mark still refreshes")

	a.handoff().hook("stop")
	require.True(t, a.peer().Handoff)
	h.gitIn(h.repo.Dir, "config", "--unset-all", "collab.peers")
	a.hook("stop")
	assert.False(t, a.peer().Handoff, "handoff needs collab.peers too")
}

func TestPeerHookStopFailureOrgNotAllowed(t *testing.T) {
	t.Parallel()
	_, a, _ := twoSessions(t)
	a.hook("session-start")
	a.fail("oauth_org_not_allowed")
	assert.Equal(t, "oauth_org_not_allowed", a.peer().Unavailable)
}

func TestPeerHookKeepsAway(t *testing.T) {
	t.Parallel()
	h, a, _ := twoSessions(t)
	a.hook("session-start")
	h.env["CLAUDE_CODE_MESSAGING_SOCKET"] = a.socket
	h.mustOK(h.base("peers", "away"))
	for _, event := range []string{"prompt", "stop", "session-start"} {
		a.hook(event)
		assert.True(t, a.peer().Away, event)
	}
	a.fail("rate_limit")
	assert.True(t, a.peer().Away)
}

func TestPeersCommand(t *testing.T) {
	t.Parallel()
	h, a, b := twoSessions(t)
	assert.Equal(t, "no sessions\n", h.mustOK(h.base("peers")).out)

	a.handoff().hook("session-start")
	b.hook("session-start")
	b.hook("prompt")

	row := func(label, state, handoff string) string {
		return `(?m)^` + label + ` +` + state + ` +` + handoff + `$`
	}
	list := func() string {
		r := h.mustOK(h.base("peers"))
		assert.Empty(t, r.err)
		return r.out
	}
	out := list()
	assert.Regexp(t, `(?m)^SESSION +STATE +HANDOFF$`, out)
	assert.Regexp(t, row("claude-one-aaaa", "idle", "yes"), out)
	assert.Regexp(t, row("claude-two-bbbb", "busy", "no"), out)

	h.env["CLAUDE_CODE_MESSAGING_SOCKET"] = b.socket
	h.mustOK(h.base("peers", "away"))
	out = list()
	assert.Regexp(t, row("claude-two-bbbb", "away", "no"), out)
	assert.Regexp(t, row("claude-one-aaaa", "idle", "yes"), out)
	assert.False(t, a.peer().Away, "away changes the caller only")

	h.mustOK(h.base("peers", "back"))
	assert.Regexp(t, row("claude-two-bbbb", "busy", "no"), list())

	b.fail("rate_limit")
	assert.Regexp(t, row("claude-two-bbbb", "unavailable", "no"), list())

	for name, socket := range map[string]string{"outside a session": "", "no record for the socket": "/tmp/none/1.sock"} {
		h.env["CLAUDE_CODE_MESSAGING_SOCKET"] = socket
		for _, sub := range []string{"away", "back"} {
			r := h.base("peers", sub)
			assert.Equal(t, cli.ExitError, r.code, name)
			assert.Regexp(t, `^collab: [^\n]+\n$`, r.err, name)
		}
	}
	assert.Equal(t, cli.ExitError, h.base("peers", "gone").code)
	assert.Equal(t, cli.ExitError, h.base("peers", "away", "back").code)
}

// failKeyGit fails every git command that names key.
type failKeyGit struct {
	gitx.Runner
	key string
}

func (f failKeyGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if slices.Contains(args, f.key) {
		return "", errors.New("git failed")
	}
	return f.Runner.Run(ctx, dir, args...)
}

func TestPeerHookRevokesWhenNotEnabled(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		disable func(*harness)
		warns   bool
	}{
		"collab.peers withdrawn": {disable: func(h *harness) { h.gitIn(h.repo.Dir, "config", "--unset-all", "collab.peers") }},
		"base config gone": {disable: func(h *harness) {
			h.gitIn(h.repo.Dir, "rm", "-q", ".collab.yaml")
			h.gitIn(h.repo.Dir, "commit", "-q", "-m", "drop config")
		}},
		"base check fails": {warns: true, disable: func(h *harness) {
			h.gitIn(h.repo.Dir, "checkout", "-q", "-b", "feature")
			h.commitIn(h.repo.Dir, "name a missing base", map[string]string{".collab.yaml": "base: nowhere\n"})
		}},
		"handoff check fails": {warns: true, disable: func(h *harness) { h.git = failKeyGit{Runner: h.git, key: "collab.handoff"} }},
	} {
		for _, event := range []string{"session-start", "prompt", "stop-failure"} {
			t.Run(name+"/"+event, func(t *testing.T) {
				h, a, _ := twoSessions(t)
				a.handoff().hook("session-start")
				require.True(t, a.peer().Handoff)
				require.False(t, a.peer().IdleSince.IsZero())

				tc.disable(h)
				r := h.mustOK(a.hookIn(h.repo.Dir, event, a.input(h.repo.Dir, "rate_limit")))
				assert.Empty(t, r.out)
				assert.Equal(t, tc.warns, r.err != "", r.err)
				assert.False(t, a.peer().Handoff)
				assert.True(t, a.peer().IdleSince.IsZero())
			})
		}
	}
}

func (s session) compact() {
	s.h.t.Helper()
	data, err := json.Marshal(map[string]string{"session_id": s.id, "cwd": s.h.repo.Dir, "source": "compact"})
	require.NoError(s.h.t, err)
	s.h.mustOK(s.hookIn(s.h.repo.Dir, "session-start", string(data)))
}

func TestPeerHookCompactKeepsIdleState(t *testing.T) {
	t.Parallel()
	_, a, _ := twoSessions(t)
	a.compact()
	assert.True(t, a.peer().IdleSince.IsZero(), "no record: the compaction can be mid-turn")

	a.hook("stop")
	idle := a.peer().IdleSince
	require.False(t, idle.IsZero())
	a.compact()
	assert.Equal(t, idle, a.peer().IdleSince, "idle stays idle")

	a.hook("prompt")
	a.compact()
	assert.True(t, a.peer().IdleSince.IsZero(), "busy stays busy")
}
