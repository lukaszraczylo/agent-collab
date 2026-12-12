package cli_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
)

// writeMarker stores a landing marker as the land run would.
func (h *harness) writeMarker(task, phase string, pid int) {
	h.t.Helper()
	path := queue.CurrentPath(filepath.Join(h.repo.Dir, ".git"))
	require.NoError(h.t, os.MkdirAll(filepath.Dir(path), dirMode))
	data, err := json.Marshal(queue.Current{
		Task: task, Phase: phase, PID: pid, Started: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	require.NoError(h.t, err)
	require.NoError(h.t, os.WriteFile(path, data, fileMode))
}

// deadPID returns the id of a process that has ended.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	require.NoError(t, cmd.Run())
	return cmd.Process.Pid
}

func TestScenarioStatusShowsLanding(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.submitWork("b", "pkg/b", map[string]string{"pkg/b/x.txt": "x\n"})
	h.writeMarker("a", queue.PhaseGates, os.Getpid())

	t.Run("text", func(t *testing.T) {
		r := h.mustOK(h.base("status"))
		assert.Regexp(t, `(?m)^a\s+landing\s`, r.out)
		assert.Regexp(t, `(?m)^b\s+queued\s`, r.out)
		assert.Regexp(t, `(?m)^landing: a, gates, \d+s$`, r.out)
	})
	t.Run("json", func(t *testing.T) {
		r := h.mustOK(h.base("status", "--json"))
		var rep struct {
			Landing struct {
				Task, Phase string
				Stale       bool
			}
			Tasks []struct{ ID, State string }
		}
		require.NoError(t, json.Unmarshal([]byte(r.out), &rep))
		assert.Equal(t, "a", rep.Landing.Task)
		assert.Equal(t, queue.PhaseGates, rep.Landing.Phase)
		assert.False(t, rep.Landing.Stale)
		states := map[string]string{}
		for _, tk := range rep.Tasks {
			states[tk.ID] = tk.State
		}
		assert.Equal(t, map[string]string{"a": "landing", "b": "queued"}, states)
	})
}

func TestScenarioStatusStaleLandingMarker(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.writeMarker("a", queue.PhaseGates, deadPID(t))

	r := h.mustOK(h.base("status"))

	assert.Regexp(t, `(?m)^a\s+queued\s`, r.out)
	assert.Contains(t, r.out, "stale landing marker: a, gates")
	assert.NotContains(t, r.out, "landing: a")
	assert.Equal(t, cli.ExitOK, r.code)
}

func TestScenarioUnsubmitThenSubmitMovesToBack(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wtA := h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.submitWork("b", "pkg/b", map[string]string{"pkg/b/x.txt": "x\n"})

	r := h.mustOK(h.base("unsubmit", "a"))
	assert.Contains(t, r.out, "a: unsubmitted")
	st := h.mustOK(h.base("status"))
	assert.Regexp(t, `(?m)^a\s+active\s`, st.out)
	assert.NotContains(t, st.out, "1. a")
	h.mustOK(h.cli(wtA, "", "submit"))
	st = h.mustOK(h.base("status"))
	assert.Contains(t, st.out, "1. b")
	assert.Contains(t, st.out, "2. a")

	land := h.mustOK(h.base("land"))

	assert.Less(t, strings.Index(land.out, "b: landed"), strings.Index(land.out, "a: landed"), land.out)
	var started []string
	for _, e := range h.journal() {
		if e.Event == queue.EventLandingStarted {
			started = append(started, e.Task)
		}
	}
	assert.Equal(t, []string{"b", "a"}, started)
}

func TestScenarioUnsubmitRefusals(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.start("act", "pkg/act")

	t.Run("active task", func(t *testing.T) {
		r := h.base("unsubmit", "act")
		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "only a queued task")
	})
	t.Run("missing id", func(t *testing.T) {
		r := h.base("unsubmit")
		assert.NotEqual(t, cli.ExitOK, r.code)
		assert.Contains(t, r.err, "exactly one task id")
	})
}

func TestScenarioLandNamedTaskLeavesOthersQueued(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.submitWork("b", "pkg/b", map[string]string{"pkg/b/x.txt": "x\n"})

	r := h.mustOK(h.base("land", "b"))

	assert.Contains(t, r.out, "b: landed")
	assert.NotContains(t, r.out, "a:")
	st := h.mustOK(h.base("status"))
	assert.Regexp(t, `(?m)^a\s+queued\s`, st.out)
	bad := h.base("land", "nope")
	assert.Equal(t, cli.ExitError, bad.code)
	assert.Contains(t, bad.err, "land takes queued task ids")
}

func TestScenarioSyncOfQueuedTaskRefused(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	wt := h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	tip := h.gitIn(wt, "rev-parse", "HEAD")

	r := h.cli(wt, "", "sync")

	assert.Equal(t, cli.ExitError, r.code, r.out+r.err)
	assert.Contains(t, r.err, "collab unsubmit a")
	assert.Equal(t, tip, h.gitIn(wt, "rev-parse", "HEAD"))
}
