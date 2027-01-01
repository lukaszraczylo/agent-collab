package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const gatesYAML = configYAML + `extra_gates:
  hot: 'false'
  bench: test -f pkg/a/bench.ok
gate_paths:
  - gate: bench
    paths: [pkg/a]
`

func gatedCollab(t *testing.T, extra string) *harness {
	t.Helper()
	return newHarness(t, gatesYAML+extra, map[string]string{
		"gate.sh": gateScript, "shared.txt": sharedSeed, "pkg/.keep": "",
	})
}

func (h *harness) task(id string) registry.Task {
	h.t.Helper()
	got, err := registryAt(h).Get(id)
	require.NoError(h.t, err)
	return got
}

func TestGateUnknownNameIsRefused(t *testing.T) {
	t.Parallel()
	h := gatedCollab(t, "")
	h.start("held", "pkg/held")
	h.gitIn(h.repo.Dir, "branch", "outside", "main")
	for _, args := range [][]string{
		{"start", "one", "--scope", "pkg/one", "--gate", "nope"},
		{"adopt", "one", "--branch", "outside", "--scope", "pkg/one", "--gate", "nope"},
		{"gate", "add", "held", "nope"},
	} {
		r := h.base(args...)
		assert.Equal(t, cli.ExitError, r.code, args)
		assert.Contains(t, r.err, "unknown extra gate", args)
	}
	assert.NotContains(t, h.base("status").out, "one ")
	assert.Empty(t, h.task("held").Gates)
}

func TestGateRequestedOnStartRunsAtLanding(t *testing.T) {
	t.Parallel()
	h := gatedCollab(t, "")
	r := h.mustOK(h.base("start", "one", "--scope", "pkg/one", "--gate", "hot"))
	wt := h.worktree("one")
	require.Contains(t, r.out, wt)
	h.commitIn(wt, "work", map[string]string{"pkg/one/x": "x\n"})
	h.mustOK(h.cli(wt, "", "submit"))

	h.base("land")

	assert.Equal(t, registry.StateRejected, h.task("one").State)
	assert.Contains(t, h.task("one").Detail, "false")
}

func TestGatePathsSelectByChangedPath(t *testing.T) {
	t.Parallel()
	h := gatedCollab(t, "")
	h.submitWork("outside", "pkg/b", map[string]string{"pkg/b/x": "x\n"})
	h.submitWork("inside", "pkg/a", map[string]string{"pkg/a/x": "x\n"})

	h.base("land")

	assert.Equal(t, registry.StateLanded, h.task("outside").State)
	assert.Equal(t, registry.StateRejected, h.task("inside").State)
	assert.Contains(t, h.task("inside").Detail, "bench.ok")
}

func TestGateAddAppliesToVerifyAndStatus(t *testing.T) {
	t.Parallel()
	h := gatedCollab(t, "")
	wt := h.start("one", "pkg/one")
	h.commitIn(wt, "work", map[string]string{"pkg/one/x": "x\n"})
	h.mustOK(h.cli(wt, "", "verify"))

	h.mustOK(h.base("gate", "add", "one", "hot"))

	r := h.cli(wt, "", "verify")
	assert.NotEqual(t, cli.ExitOK, r.code)
	assert.Contains(t, h.base("status").out, "one: extra gates hot")
	assert.Contains(t, h.base("status", "--json").out, `"gates": [`)
}

func TestGateRequireGreenUsesTheSameList(t *testing.T) {
	t.Parallel()
	h := gatedCollab(t, "require_green: true\n")
	wt := h.start("one", "pkg/a")
	h.commitIn(wt, "work", map[string]string{"pkg/a/bench.ok": ""})
	h.mustOK(h.cli(wt, "", "verify"))
	h.mustOK(h.cli(wt, "", "submit"))
}

func TestGateAddVoidsAnOlderGreenRecord(t *testing.T) {
	t.Parallel()
	h := gatedCollab(t, "require_green: true\n")
	wt := h.start("one", "pkg/one")
	h.commitIn(wt, "work", map[string]string{"pkg/one/x": "x\n"})
	h.mustOK(h.cli(wt, "", "verify"))
	h.mustOK(h.base("gate", "add", "one", "hot"))

	r := h.cli(wt, "", "submit")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "no green record")
}

func TestGateRemovedFromTheConfigFailsClosed(t *testing.T) {
	t.Parallel()
	h := gatedCollab(t, "")
	h.submitWork("one", "pkg/one", map[string]string{"pkg/one/x": "x\n"})
	held := h.task("one")
	held.Gates = []string{"gone"}
	require.NoError(t, registryAt(h).Put(held))

	h.base("land")

	assert.Equal(t, registry.StateRejected, h.task("one").State)
	assert.Contains(t, h.task("one").Detail, "unknown extra gate")
}

func TestGateTaskRecordIsUnreadableToOlderBuilds(t *testing.T) {
	t.Parallel()
	h := gatedCollab(t, "")
	h.start("plain", "pkg/plain")
	h.mustOK(h.base("start", "gated", "--scope", "pkg/gated", "--gate", "hot"))

	assert.Equal(t, registry.FormatVersion, h.task("plain").Version)
	assert.Greater(t, h.task("gated").Version, registry.FormatVersion)
}

func TestGateFollowsAHandoff(t *testing.T) {
	t.Parallel()
	h := gatedCollab(t, "")
	a := newSession(t, h, "aaaa1111", ".claude-one").optIn().handoff()
	b := newSession(t, h, "bbbb2222", ".claude-two").optIn().handoff()
	a.hook("session-start")
	b.hook("session-start")
	h.wait()

	h.mustOK(a.run("brief", "handoff", "one", "--scope", "pkg/one", "--gate", "hot", "--brief", "-"))

	assert.Equal(t, []string{"hot"}, h.task("one").Gates)
	r := a.run("", "handoff", "accept", "one", "--gate", "hot")
	assert.Equal(t, cli.ExitError, r.code)
}
