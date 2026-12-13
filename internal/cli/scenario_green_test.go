package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
	"github.com/lukaszraczylo/agent-collab/internal/green"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	fieldGates  = "gates"
	gatesReused = "reused"
)

// greenHarness is a collab repository whose gate appends a line to a counter file outside it.
type greenHarness struct {
	*harness
	counter string
}

// newGreen creates a repository with the given config lines after the counting gate.
func newGreen(t *testing.T, extra string) *greenHarness {
	t.Helper()
	counter := filepath.Join(t.TempDir(), "gate-count.txt")
	cfg := "base: main\ngates:\n  - 'echo x >> " + counter + "'\n" + extra
	h := newHarness(t, cfg, map[string]string{"pkg/.keep": "", "shared.txt": sharedSeed})
	return &greenHarness{harness: h, counter: counter}
}

func (g *greenHarness) runs() int {
	g.t.Helper()
	data, err := os.ReadFile(g.counter) // #nosec G304 -- test path under t.TempDir
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(g.t, err)
	return strings.Count(string(data), "x\n")
}

// work starts a task and commits one file in its scope; the task stays active.
func (g *greenHarness) work(id string) string {
	g.t.Helper()
	wt := g.start(id, "pkg/"+id)
	g.commitIn(wt, id+" work", map[string]string{"pkg/" + id + "/x.txt": id + "\n"})
	return wt
}

func (g *greenHarness) landed(id string) map[string]string {
	g.t.Helper()
	for _, e := range g.journal() {
		if e.Event == queue.EventLanded && e.Task == id {
			return e.Fields
		}
	}
	g.t.Fatalf("no landed entry for %s", id)
	return nil
}

func (g *greenHarness) verifiedEntries() []registry.Entry {
	g.t.Helper()
	var out []registry.Entry
	for _, e := range g.journal() {
		if e.Event == green.EventVerified {
			out = append(out, e)
		}
	}
	return out
}

// markLanding writes the marker of a landing in progress that has made its head.
func (g *greenHarness) markLanding(task, head string) {
	g.t.Helper()
	path := queue.CurrentPath(filepath.Join(g.repo.Dir, ".git"))
	require.NoError(g.t, os.MkdirAll(filepath.Dir(path), dirMode))
	data, err := json.Marshal(queue.Current{
		Task: task, Phase: queue.PhaseGates, PID: os.Getpid(), Head: head, Started: time.Now(),
	})
	require.NoError(g.t, err)
	require.NoError(g.t, os.WriteFile(path, data, fileMode))
}

func (g *greenHarness) clearMarker() {
	g.t.Helper()
	require.NoError(g.t, os.Remove(queue.CurrentPath(filepath.Join(g.repo.Dir, ".git"))))
}

func TestScenarioVerifyThenLandReusesGates(t *testing.T) {
	t.Parallel()
	g := newGreen(t, "reuse_green: on\n")
	wt := g.work("a")
	head := g.gitIn(wt, "rev-parse", "HEAD")

	r := g.mustOK(g.cli(wt, "", "verify"))

	assert.Equal(t, "collab: a: green at "+head[:8]+" on "+g.mainTip()[:8]+"\n", r.out)
	assert.NotContains(t, r.err, "will not use")
	assert.Equal(t, 1, g.runs())
	require.Len(t, g.verifiedEntries(), 1)

	g.mustOK(g.cli(wt, "", "submit"))
	r = g.mustOK(g.base("land"))

	assert.Contains(t, r.out, "a: landed")
	assert.Contains(t, r.err, "collab: a: gates reused (green record ")
	assert.NotContains(t, r.err, "gate 1/1", "no gate starts")
	assert.Equal(t, 1, g.runs(), "land must not run the gate again")
	assert.Equal(t, gatesReused, g.landed("a")[fieldGates])
}

func TestScenarioVerifyByIDFromTheBaseCheckout(t *testing.T) {
	t.Parallel()
	g := newGreen(t, "reuse_green: on\n")
	g.work("a")

	r := g.mustOK(g.base("verify", "a"))

	assert.Contains(t, r.out, "collab: a: green at ")
	assert.Equal(t, 1, g.runs())
}

func TestScenarioVerifyNotesWhenReuseIsOff(t *testing.T) {
	t.Parallel()
	g := newGreen(t, "")
	wt := g.work("a")

	r := g.mustOK(g.cli(wt, "", "verify"))

	assert.Contains(t, r.out, "collab: a: green at ")
	assert.Contains(t, r.err, "reuse_green is off; collab land will not use this record")
	g.mustOK(g.cli(wt, "", "submit"))
	g.mustOK(g.base("land"))
	assert.Equal(t, 2, g.runs(), "with reuse_green off land runs the gate")
	assert.NotContains(t, g.landed("a"), fieldGates)
}

func TestScenarioVerifyRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		prepare  func(g *greenHarness, wt string)
		name     string
		wantErr  string
		wantCode int
	}{
		{
			name: "dirty tracked file",
			prepare: func(g *greenHarness, wt string) {
				require.NoError(t, os.WriteFile(filepath.Join(wt, "pkg", "a", "x.txt"), []byte("edited\n"), fileMode))
			},
			wantErr: "uncommitted", wantCode: cli.ExitError,
		},
		{
			name: "untracked file",
			prepare: func(g *greenHarness, wt string) {
				require.NoError(t, os.WriteFile(filepath.Join(wt, "pkg", "a", "new.txt"), []byte("n\n"), fileMode))
			},
			wantErr: "uncommitted", wantCode: cli.ExitError,
		},
		{
			name: "base moved since the branch started",
			prepare: func(g *greenHarness, wt string) {
				g.commitIn(g.repo.Dir, "main moves", map[string]string{"shared.txt": "line1\nline2\nline3\nline4\n"})
			},
			wantErr: "run collab sync first", wantCode: cli.ExitError,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGreen(t, "reuse_green: on\n")
			wt := g.work("a")
			tc.prepare(g, wt)

			r := g.cli(wt, "", "verify")

			assert.Equal(t, tc.wantCode, r.code, "stdout: %s\nstderr: %s", r.out, r.err)
			assert.Contains(t, r.err, tc.wantErr)
			assert.Zero(t, g.runs(), "no gate may run")
			assert.Empty(t, g.verifiedEntries())
		})
	}
}

func TestScenarioVerifyAfterSyncPasses(t *testing.T) {
	t.Parallel()
	g := newGreen(t, "reuse_green: on\n")
	wt := g.work("a")
	g.commitIn(g.repo.Dir, "main moves", map[string]string{"shared.txt": "line1\nline2\nline3\nline4\n"})
	require.Equal(t, cli.ExitError, g.cli(wt, "", "verify").code)

	g.mustOK(g.cli(wt, "", "sync"))
	r := g.mustOK(g.cli(wt, "", "verify"))

	assert.Contains(t, r.out, "on "+g.mainTip()[:8])
}

func TestScenarioVerifyFailingGate(t *testing.T) {
	t.Parallel()
	g := newGreen(t, "reuse_green: on\n")
	wt := g.work("a")
	g.repo.Write(".collab.yaml", "base: main\nreuse_green: on\ngates:\n  - 'echo x >> "+g.counter+"; echo boom; exit 1'\n")
	g.repo.Commit("failing gate", ".collab.yaml")
	g.mustOK(g.cli(wt, "", "sync"))

	r := g.cli(wt, "", "verify")

	assert.Equal(t, cli.ExitIncomplete, r.code, "stdout: %s\nstderr: %s", r.out, r.err)
	assert.Contains(t, r.out, "boom")
	assert.Empty(t, g.verifiedEntries())
	assert.NoDirExists(t, filepath.Join(g.repo.Dir, ".git", "collab", "green"))
}

func TestScenarioVerifyNeedsATaskBranch(t *testing.T) {
	t.Parallel()
	g := newGreen(t, "")

	r := g.base("verify")

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "agent/<id>")
}

func TestScenarioRequireGreen(t *testing.T) {
	t.Parallel()
	g := newGreen(t, "reuse_green: on\nrequire_green: true\n")
	wt := g.work("a")

	r := g.cli(wt, "", "submit")
	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "collab verify")
	assert.Equal(t, registry.StateActive, g.taskState("a"))

	g.mustOK(g.cli(wt, "", "verify"))
	g.mustOK(g.cli(wt, "", "submit"))
	assert.Equal(t, registry.StateQueued, g.taskState("a"))

	t.Run("a new commit needs a new verify", func(t *testing.T) {
		g.mustOK(g.cli(wt, "", "unsubmit", "a"))
		g.commitIn(wt, "more", map[string]string{"pkg/a/y.txt": "y\n"})
		r := g.cli(wt, "", "submit")
		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "collab verify")
	})
}

func (g *greenHarness) taskState(id string) registry.State {
	g.t.Helper()
	tk, err := registryAt(g.harness).Get(id)
	require.NoError(g.t, err)
	return tk.State
}

func TestScenarioVerifyAhead(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (g *greenHarness, wtA, wtB, headA string) {
		g = newGreen(t, "reuse_green: on\n")
		wtA, wtB = g.work("a"), g.work("b")
		headA = g.gitIn(wtA, "rev-parse", "HEAD")
		g.mustOK(g.cli(wtA, "", "submit"))
		g.markLanding("a", headA)
		return g, wtA, wtB, headA
	}

	t.Run("when the landing ahead lands the record is reused", func(t *testing.T) {
		t.Parallel()
		g, _, wtB, headA := setup(t)

		r := g.mustOK(g.cli(wtB, "", "verify", "--ahead"))

		assert.Contains(t, r.out, "collab: b: green at ")
		assert.Contains(t, r.out, " on "+headA[:8], "the record names the landing head as its base")
		assert.Equal(t, 1, g.runs())
		entries, err := os.ReadDir(filepath.Join(queue.LandRoot(filepath.Join(g.repo.Dir, ".git"))))
		if err == nil {
			assert.Empty(t, entries, "the throwaway worktree is gone")
		}

		// a lands: here a real land run does it, so the base moves to exactly the marker head.
		g.clearMarker()
		g.mustOK(g.base("land", "a"))
		require.Equal(t, headA, g.mainTip())
		require.Equal(t, 2, g.runs(), "a ran its own gate")
		g.mustOK(g.cli(wtB, "", "submit"))
		r = g.mustOK(g.base("land"))

		assert.Contains(t, r.out, "b: landed")
		assert.Equal(t, 2, g.runs(), "b reuses the record made ahead")
		assert.Equal(t, gatesReused, g.landed("b")[fieldGates])
	})

	t.Run("when the landing ahead is rejected b runs its gates", func(t *testing.T) {
		t.Parallel()
		g, _, wtB, _ := setup(t)
		g.mustOK(g.cli(wtB, "", "verify", "--ahead"))
		require.Equal(t, 1, g.runs())

		g.clearMarker()
		g.setState("a", registry.StateRejected)
		g.mustOK(g.cli(wtB, "", "submit"))
		r := g.mustOK(g.base("land", "b"))

		assert.Contains(t, r.out, "b: landed")
		assert.Equal(t, 2, g.runs(), "no record matches a base that never reached the head")
		assert.NotContains(t, g.landed("b"), fieldGates)
	})

	t.Run("no landing in progress", func(t *testing.T) {
		t.Parallel()
		g, _, wtB, _ := setup(t)
		g.clearMarker()

		r := g.cli(wtB, "", "verify", "--ahead")

		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "no landing is in progress")
		assert.Zero(t, g.runs())
	})

	t.Run("landing has no head yet", func(t *testing.T) {
		t.Parallel()
		g, _, wtB, _ := setup(t)
		g.markLanding("a", "")

		r := g.cli(wtB, "", "verify", "--ahead")

		assert.Equal(t, cli.ExitError, r.code)
		assert.Contains(t, r.err, "has not made its head")
	})

	t.Run("conflict with the landing in progress", func(t *testing.T) {
		t.Parallel()
		g := newGreen(t, "reuse_green: on\nshared:\n  - shared.txt\n")
		wtA, wtB := g.start("a", "pkg/a"), g.start("b", "pkg/b")
		g.commitIn(wtA, "a edits shared", map[string]string{"shared.txt": "line1\nfrom a\nline3\n"})
		g.commitIn(wtB, "b edits shared", map[string]string{"shared.txt": "line1\nfrom b\nline3\n"})
		g.markLanding("a", g.gitIn(wtA, "rev-parse", "HEAD"))

		r := g.cli(wtB, "", "verify", "--ahead")

		assert.Equal(t, cli.ExitIncomplete, r.code, "stdout: %s\nstderr: %s", r.out, r.err)
		assert.Contains(t, r.out, "conflicts with the landing in progress")
		assert.Zero(t, g.runs())
		assert.Empty(t, g.verifiedEntries())
	})
}

func (g *greenHarness) setState(id string, state registry.State) {
	g.t.Helper()
	reg := registryAt(g.harness)
	tk, err := reg.Get(id)
	require.NoError(g.t, err)
	tk.State = state
	require.NoError(g.t, reg.Put(tk))
}

const (
	eventAheadStarted  = "ahead-started"
	eventAheadFinished = "ahead-finished"
	eventAheadSkipped  = "ahead-skipped"
	fieldResult        = "result"
	fieldBehind        = "behind"
	aheadAuto          = "verify_ahead: auto\nverify_ahead_max_load: 1000000\n"
)

// aheadGate logs "<phase> <task>" per gate run. The land gate of a waits until b's ahead gate has
// started, so the two overlap. holdB makes the ahead gate of b hang, and failA makes a's land gate fail.
func aheadGate(holdB, failA bool) string {
	script := `echo "$COLLAB_PHASE $COLLAB_TASK" >> "$GATE_LOG"
if [ "$COLLAB_PHASE $COLLAB_TASK" = "land a" ]; then
  i=0
  while ! grep -q 'verify b' "$GATE_LOG" && [ $i -lt 100 ]; do sleep 0.1; i=$((i+1)); done
`
	if failA {
		script += "  exit 1\n"
	}
	script += "fi\n"
	if holdB {
		script += "[ \"$COLLAB_PHASE $COLLAB_TASK\" = \"verify b\" ] && sleep 60\n"
	}
	return script + "exit 0\n"
}

// aheadHarness is a repository whose gate script logs each run to a file outside it.
type aheadHarness struct {
	*greenHarness
	log string
}

func newAhead(t *testing.T, extra, script string) *aheadHarness {
	t.Helper()
	dir := t.TempDir()
	gateLog, gatePath := filepath.Join(dir, "gate.log"), filepath.Join(dir, "gate.sh")
	// The log path travels in the script, not the environment, which the harness does not forward.
	body := "GATE_LOG=" + gateLog + "\n" + script
	require.NoError(t, os.WriteFile(gatePath, []byte(body), fileMode))
	cfg := "base: main\nreuse_green: on\n" + extra + "gates:\n  - 'sh " + gatePath + "'\n"
	h := newHarness(t, cfg, map[string]string{"pkg/.keep": "", "shared.txt": sharedSeed})
	return &aheadHarness{greenHarness: &greenHarness{harness: h}, log: gateLog}
}

// phaseRuns counts the gate runs of one task in one phase.
func (a *aheadHarness) phaseRuns(phase, task string) int {
	a.t.Helper()
	data, err := os.ReadFile(a.log) // #nosec G304 -- test path under t.TempDir
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(a.t, err)
	return strings.Count(string(data), phase+" "+task+"\n")
}

func (a *aheadHarness) events(name string) []registry.Entry {
	a.t.Helper()
	var out []registry.Entry
	for _, e := range a.journal() {
		if e.Event == name {
			out = append(out, e)
		}
	}
	return out
}

// queueTwo starts a and b, each with one commit, and queues them in that order.
func (a *aheadHarness) queueTwo() {
	a.t.Helper()
	wtA, wtB := a.work("a"), a.work("b")
	a.mustOK(a.cli(wtA, "", "submit"))
	a.mustOK(a.cli(wtB, "", "submit"))
}

func TestScenarioAutoAheadVerifiesNextTaskDuringLanding(t *testing.T) {
	t.Parallel()
	a := newAhead(t, aheadAuto, aheadGate(false, false))
	a.queueTwo()

	r := a.mustOK(a.base("land"))

	assert.Contains(t, r.out, "a: landed")
	assert.Contains(t, r.out, "b: landed")
	assert.Equal(t, 1, a.phaseRuns("verify", "b"), "b gates run once, ahead")
	assert.Zero(t, a.phaseRuns("land", "b"), "b must reuse the record made ahead")
	assert.Equal(t, 1, a.phaseRuns("land", "a"))
	assert.Equal(t, gatesReused, a.landed("b")[fieldGates])
	require.Len(t, a.events(eventAheadStarted), 1)
	started := a.events(eventAheadStarted)[0]
	assert.Equal(t, "b", started.Task)
	assert.Equal(t, "a", started.Fields[fieldBehind])
	assert.NotEmpty(t, started.Fields["base_tip"])
	require.Len(t, a.events(eventAheadFinished), 1)
	assert.Equal(t, "green", a.events(eventAheadFinished)[0].Fields[fieldResult])
	assert.Contains(t, r.err, "collab: ahead-started: b on ")
	assert.Contains(t, r.err, " behind a\n")
	assert.Contains(t, r.err, "collab: ahead-finished: b green in ")
}

func TestScenarioAutoAheadCancelledWhenLandingFails(t *testing.T) {
	t.Parallel()
	a := newAhead(t, aheadAuto, aheadGate(true, true))
	a.queueTwo()

	r := a.base("land")

	assert.Equal(t, cli.ExitIncomplete, r.code, "stdout: %s\nstderr: %s", r.out, r.err)
	assert.Contains(t, r.out, "a: rejected")
	assert.Contains(t, r.out, "b: landed")
	assert.Equal(t, 1, a.phaseRuns("verify", "b"))
	assert.Equal(t, 1, a.phaseRuns("land", "b"), "b runs its own gate once a failed")
	require.Len(t, a.events(eventAheadFinished), 1)
	assert.Equal(t, "cancelled", a.events(eventAheadFinished)[0].Fields[fieldResult])
	assert.NotContains(t, a.landed("b"), fieldGates)
	assert.NoDirExists(t, filepath.Join(queue.LandRoot(filepath.Join(a.repo.Dir, ".git")), "_ahead-b"))
}

func TestScenarioAutoAheadOffByDefault(t *testing.T) {
	t.Parallel()
	a := newAhead(t, "", aheadGate(false, false))
	a.queueTwo()

	r := a.mustOK(a.base("land"))

	assert.Contains(t, r.out, "b: landed")
	assert.Zero(t, a.phaseRuns("verify", "b"))
	assert.Equal(t, 1, a.phaseRuns("land", "b"))
	for _, name := range []string{eventAheadStarted, eventAheadFinished, eventAheadSkipped} {
		assert.Empty(t, a.events(name), name)
	}
	assert.NotContains(t, r.out+r.err, "ahead")
}
