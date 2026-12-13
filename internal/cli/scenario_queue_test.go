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

func TestScenarioStatusUnreadableLandingMarker(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"zero length": "", "garbage": "{not json"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newCollab(t)
			h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
			path := queue.CurrentPath(filepath.Join(h.repo.Dir, ".git"))
			require.NoError(t, os.MkdirAll(filepath.Dir(path), dirMode))
			require.NoError(t, os.WriteFile(path, []byte(content), fileMode))

			r := h.mustOK(h.base("status"))

			assert.Regexp(t, `(?m)^a\s+queued\s`, r.out)
			assert.Contains(t, r.err, "unreadable landing marker")
			assert.Contains(t, r.out, "stale landing marker")
			assert.Equal(t, cli.ExitOK, r.code)

			j := h.mustOK(h.base("status", "--json"))
			assert.Contains(t, j.out, `"stale": true`)
		})
	}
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

// slowGateHarness has a gate that sleeps on the first task and writes an artifact.
func slowGateHarness(t *testing.T, extra string) *harness {
	t.Helper()
	cfg := "base: main\ngate_timeout: 1s\n" + extra + "gates:\n  - sh slow.sh\n"
	return newHarness(t, cfg, map[string]string{
		"slow.sh":   "mkdir -p out; echo report > out/report.txt; echo started; if [ -f pkg/a/x.txt ]; then sleep 61.41; fi\n",
		"pkg/.keep": "",
	})
}

func TestScenarioGateTimeoutRejectsTask(t *testing.T) {
	t.Parallel()
	h := slowGateHarness(t, "artifacts:\n  - out\n")
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.submitWork("b", "pkg/b", map[string]string{"pkg/b/x.txt": "x\n"})
	before := h.mainTip()

	r := h.base("land")

	assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
	assert.Contains(t, r.out, "a: rejected")
	assert.Contains(t, r.out, "gate timed out after 1s: sh slow.sh")
	assert.Contains(t, r.out, "b: landed")
	assert.NotEqual(t, before, h.mainTip())
	assert.Contains(t, r.err, "collab: a: gate 1/1 sh slow.sh (log: ")
	common := filepath.Join(h.repo.Dir, ".git")
	log, err := os.ReadFile(filepath.Join(common, "collab", "logs", "a.log")) // #nosec G304 -- test path
	require.NoError(t, err)
	assert.Contains(t, string(log), "started")
	assert.FileExists(t, filepath.Join(common, "collab", "rejected", "a", "out", "report.txt"))
	assert.Contains(t, r.out, filepath.Join(common, "collab", "rejected", "a"))
	assert.Error(t, exec.Command("pgrep", "-f", "sleep 61.41").Run(), "a gate process survived the timeout")
}

func TestScenarioDirtyBaseRefusedBeforeGate(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "counter")
	h := newHarness(t, "base: main\ngates:\n  - echo run >> "+counter+"\n", map[string]string{"pkg/.keep": ""})
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	require.NoError(t, os.WriteFile(filepath.Join(h.repo.Dir, "README.md"), []byte("local edit\n"), fileMode))

	r := h.base("land")

	assert.Equal(t, cli.ExitError, r.code, r.out+r.err)
	assert.Contains(t, r.err, "tracked changes")
	assert.NoFileExists(t, counter, "a gate ran against a dirty base")
	var failed int
	for _, e := range h.journal() {
		if e.Event == queue.EventLandFailed {
			failed++
		}
	}
	assert.Equal(t, 1, failed)
}

func TestScenarioDoctorIgnoresLandingMarker(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.writeMarker("a", queue.PhaseGates, os.Getpid())

	r := h.base("doctor")

	assert.NotContains(t, r.out, "land-leftover", r.out+r.err)
	assert.NotContains(t, r.out, "landing.json")
}

func TestScenarioQueueMove(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	for _, id := range []string{"a", "b", "c"} {
		h.submitWork(id, "pkg/"+id, map[string]string{"pkg/" + id + "/x.txt": "x\n"})
	}

	r := h.mustOK(h.base("queue", "move", "c", "first"))
	assert.Contains(t, r.out, "c: moved to 1 of 3")
	st := h.mustOK(h.base("status"))
	assert.Less(t, strings.Index(st.out, "1. c"), strings.Index(st.out, "2. a"), st.out)
	h.mustOK(h.base("queue", "move", "c", "last"))
	h.mustOK(h.base("queue", "move", "a", "after", "b"))

	land := h.mustOK(h.base("land"))
	assert.Less(t, strings.Index(land.out, "b: landed"), strings.Index(land.out, "a: landed"), land.out)
	assert.Less(t, strings.Index(land.out, "a: landed"), strings.Index(land.out, "c: landed"), land.out)
	moved := 0
	for _, e := range h.journal() {
		if e.Event == "queue-moved" {
			moved++
		}
	}
	assert.Equal(t, 3, moved)
}

func TestScenarioQueueMoveRefusals(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.submitWork("b", "pkg/b", map[string]string{"pkg/b/x.txt": "x\n"})
	h.start("act", "pkg/act")
	h.writeMarker("a", queue.PhaseGates, os.Getpid())

	tests := []struct {
		name string
		args string
		want string
	}{
		{"the landing task", "queue move a last", "landing right now"},
		{"an active task", "queue move act first", "only a queued task"},
		{"no subcommand", "queue", "usage: collab queue"},
		{"unknown subcommand", "queue shuffle a", "usage: collab queue"},
		{"unknown position", "queue move b middle", "position must be first, last or after"},
		{"after without a task", "queue move b after", "usage: collab queue"},
		{"extra arguments", "queue move b first x", "usage: collab queue"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := h.base(strings.Fields(tc.args)...)
			assert.NotEqual(t, cli.ExitOK, r.code, r.out)
			assert.Contains(t, r.err, tc.want)
		})
	}
}

func TestScenarioUnsubmitDuringLandRun(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	h.submitWork("b", "pkg/b", map[string]string{"pkg/b/x.txt": "x\n"})
	h.writeMarker("a", queue.PhaseGates, os.Getpid())

	other := h.mustOK(h.base("unsubmit", "b"))
	own := h.base("unsubmit", "a")

	assert.Contains(t, other.out, "b: unsubmitted")
	assert.Equal(t, cli.ExitError, own.code)
	assert.Contains(t, own.err, "landing right now")
}

func TestScenarioLandHoldsProtectedTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "base: main\nprotect:\n  - infra\n", map[string]string{"pkg/.keep": "", "infra/.keep": ""})
	h.submitWork("held", "infra", map[string]string{"infra/x.txt": "x\n"})
	h.submitWork("free", "pkg/free", map[string]string{"pkg/free/x.txt": "x\n"})

	r := h.base("land")

	assert.Equal(t, cli.ExitIncomplete, r.code, r.out+r.err)
	assert.Contains(t, r.out, "held: held")
	assert.Contains(t, r.out, "held: touches protected paths infra/x.txt; approve with collab scope add held --allow-protected")
	assert.Contains(t, r.out, "free: landed")
	st := h.mustOK(h.base("status"))
	assert.Regexp(t, `(?m)^held\s+queued\s`, st.out)
}

func TestScenarioLandWarnsOnUnreadableJournal(t *testing.T) {
	t.Parallel()
	h := newCollab(t)
	h.submitWork("a", "pkg/a", map[string]string{"pkg/a/x.txt": "x\n"})
	path := filepath.Join(h.repo.Dir, ".git", "collab", "journal.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, fileMode) // #nosec G304 -- test path
	require.NoError(t, err)
	_, err = f.WriteString("not json\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	r := h.mustOK(h.base("land"))

	assert.Contains(t, r.out, "a: landed")
	assert.Contains(t, r.err, "collab: warning: journal has 1 unreadable lines, so task a may have an interrupted landing")
}
