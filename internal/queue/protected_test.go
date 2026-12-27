package queue_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const protectCfg = "base: main\nprotect:\n  - infra\n"

func TestProtectedPathsHoldTheTask(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		files map[string]string
		paths string
	}{
		{"protect entry", map[string]string{"infra/x.txt": "x\n"}, "infra/x.txt"},
		{"protect entry in another case", map[string]string{"Infra/x.txt": "x\n"}, "Infra/x.txt"},
		{"config file", map[string]string{".collab.yaml": protectCfg + "gates: []\n"}, ".collab.yaml"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGreenEnv(t, "off", "")
			g.repo.Write(".collab.yaml", "base: main\nreuse_green: off\nprotect:\n  - infra\ngates:\n  - '"+g.gate+"'\n")
			g.repo.Commit("protect", ".collab.yaml")
			before := g.baseSHA()
			g.addTask("held", tc.files)
			g.addTask("free", map[string]string{"free.txt": "f\n"})

			out := g.mustLand()

			require.Len(t, out, 2)
			assert.Equal(t, "held", out[0].Task)
			assert.Equal(t, registry.StateQueued, out[0].State)
			assert.Equal(t, []string{tc.paths}, out[0].Held)
			assert.Contains(t, out[0].Detail, "held: touches protected paths "+tc.paths)
			assert.Contains(t, out[0].Detail, "approve with collab scope add held --allow-protected")
			assert.Equal(t, registry.StateLanded, out[1].State, "the run goes on with the next task")
			assert.Equal(t, 1, g.runs(), "no gate ran for the held task")
			assert.NotEqual(t, before, g.baseSHA())
			assert.Equal(t, registry.StateQueued, g.task("held").State)
			held := g.events("protected-held")
			require.Len(t, held, 1)
			assert.Equal(t, "held", held[0].Task)
			assert.Equal(t, tc.paths, held[0].Fields["paths"])
			assert.Empty(t, g.events(queue.EventRejected))
			g.requireNoLandDirs()
		})
	}
}

func TestHeldTaskLandsAfterApprovalWithoutResubmit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, protectCfg, nil)
	e.addTask("held", map[string]string{"infra/x.txt": "x\n"})
	out := e.mustLand()
	require.Len(t, out, 1)
	require.Equal(t, registry.StateQueued, out[0].State)

	e.setTask("held", func(tk *registry.Task) { tk.AllowProtected = true })
	out = e.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Equal(t, []string{"infra/x.txt"}, out[0].Protected)
	landed := e.events("protected-landed")
	require.Len(t, landed, 1)
	assert.Equal(t, "infra/x.txt", landed[0].Fields["paths"])
	assert.FileExists(t, filepath.Join(e.repo.Dir, "infra", "x.txt"))
}

func TestUnprotectedLandingJournalsNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, protectCfg, nil)
	e.addTask("a", map[string]string{"src/a.txt": "a\n"})
	e.mustLand()
	assert.Empty(t, e.events("protected-held"))
	assert.Empty(t, e.events("protected-landed"))
}

func TestAllowProtectedLandsAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t, protectCfg, nil)
	e.addTask("a", map[string]string{"infra/a.txt": "a\n"})
	e.setTask("a", func(tk *registry.Task) { tk.AllowProtected = true })
	out := e.mustLand()
	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Empty(t, e.events("protected-held"))
	assert.Len(t, e.events("protected-landed"), 1)
}

func TestWaivedFindingsAreInTheOutcome(t *testing.T) {
	t.Parallel()
	e := newEnv(t, plainCfg, nil)
	e.opts.Checks = []check.Check{&fakeCheck{name: "guard", findings: []check.Finding{
		{Check: "guard", Path: "a.txt", Commit: "abc123", Reason: "rewrite", Waived: true},
	}}}
	e.addTask("t1", map[string]string{"a.txt": "a\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	require.Len(t, out[0].Waived, 1)
	assert.Equal(t, "abc123", out[0].Waived[0].Commit)
	assert.Equal(t, "a.txt", out[0].Waived[0].Path)
	assert.Equal(t, "rewrite", out[0].Waived[0].Reason)
}
