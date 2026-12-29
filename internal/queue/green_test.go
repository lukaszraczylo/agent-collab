package queue_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/green"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	fieldGates      = "gates"
	fieldWouldReuse = "would_reuse"
	gatesReused     = "reused"
	counterName     = "gate-count.txt"
)

// greenEnv is an env whose single gate appends a line to a counter file outside the repository.
type greenEnv struct {
	*env
	counter string
	gate    string
}

func newGreenEnv(t *testing.T, mode string, extraGate string) *greenEnv {
	t.Helper()
	counter := filepath.Join(t.TempDir(), counterName)
	gate := "echo x >> " + counter
	if extraGate != "" {
		gate += " && " + extraGate
	}
	cfg := "base: main\nreuse_green: " + mode + "\ngates:\n  - '" + gate + "'\n"
	return &greenEnv{env: newEnv(t, cfg, nil), counter: counter, gate: gate}
}

// runs returns how many times the gate ran.
func (g *greenEnv) runs() int {
	g.t.Helper()
	data, err := os.ReadFile(g.counter) // #nosec G304 -- test path under t.TempDir
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(g.t, err)
	return strings.Count(string(data), "x\n")
}

func (g *greenEnv) config() *config.Config {
	g.t.Helper()
	cfg, err := config.LoadRef(context.Background(), g.repo.Git, g.common, "refs/heads/"+baseBranch)
	require.NoError(g.t, err)
	return cfg
}

func (g *greenEnv) verifyOpts(id, phase string) queue.VerifyOptions {
	g.t.Helper()
	t := g.task(id)
	return queue.VerifyOptions{
		Git: g.opts.Git, Sh: g.opts.Sh, Reg: g.reg, Checks: g.opts.Checks, Cfg: g.config(),
		Task: t, Dir: t.Worktree, CommonDir: g.common, BaseTip: g.baseSHA(), Phase: phase,
	}
}

func (g *greenEnv) verify(id string) queue.VerifyResult {
	g.t.Helper()
	res, err := queue.Verify(context.Background(), g.verifyOpts(id, green.PhaseVerify))
	require.NoError(g.t, err)
	return res
}

func (g *greenEnv) records() []string {
	g.t.Helper()
	entries, err := os.ReadDir(filepath.Join(g.common, "collab", "green"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(g.t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (g *greenEnv) landedFields(id string) map[string]string {
	g.t.Helper()
	for _, en := range g.events(queue.EventLanded) {
		if en.Task == id {
			return en.Fields
		}
	}
	g.t.Fatalf("no landed entry for %s", id)
	return nil
}

func TestVerifyThenLandReusesGates(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})

	res := g.verify("a")
	require.True(t, res.Green, res.Detail)
	require.Equal(t, 1, g.runs())
	require.Len(t, g.records(), 1)

	var reused []queue.GateReuse
	g.opts.OnReuse = func(r queue.GateReuse) { reused = append(reused, r) }
	var gateStarts int
	g.opts.OnGate = func(queue.GateStart) { gateStarts++ }
	out := g.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Equal(t, 1, g.runs(), "the landing gate must not run again")
	assert.Zero(t, gateStarts)
	assert.Equal(t, gatesReused, g.landedFields("a")[fieldGates])
	require.Len(t, reused, 1)
	assert.Equal(t, "a", reused[0].Task)
	assert.NotEmpty(t, reused[0].Record)
	assert.Len(t, g.events(queue.EventLanded), 1)
}

func TestLandReuseMisses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		// disturb runs after the verify and before the land.
		disturb func(g *greenEnv)
		name    string
	}{
		{name: "base moved", disturb: func(g *greenEnv) {
			g.commitOnMain("other", map[string]string{"other.txt": "o\n"})
		}},
		{name: "tree differs", disturb: func(g *greenEnv) {
			tk := g.task("a")
			g.commitIn(tk.Worktree, "more", map[string]string{"more.txt": "m\n"})
			g.setTask("a", func(t *registry.Task) { t.SubmittedSHA = g.git(tk.Worktree, "rev-parse", "HEAD") })
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGreenEnv(t, "on", "")
			g.addTask("a", map[string]string{"a.txt": "a\n"})
			require.True(t, g.verify("a").Green)
			tc.disturb(g)

			out := g.mustLand()

			require.Len(t, out, 1)
			assert.Equal(t, registry.StateLanded, out[0].State)
			assert.Equal(t, 2, g.runs(), "the gate must run again")
			assert.Empty(t, g.landedFields("a")[fieldGates])
		})
	}
}

func TestLandReuseMissWhenGatesChanged(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	other := g.config()
	other.Gates = []string{g.gate + " # edited"}
	opts := g.verifyOpts("a", green.PhaseVerify)
	opts.Cfg = other
	res, err := queue.Verify(context.Background(), opts)
	require.NoError(t, err)
	require.True(t, res.Green, res.Detail)

	g.mustLand()

	assert.Equal(t, 2, g.runs(), "a record of another gate list must not match")
	assert.Empty(t, g.landedFields("a")[fieldGates])
}

func TestLandWritesRecordThenNextLandingReuses(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.mustLand()
	require.Equal(t, 1, g.runs())
	require.Len(t, g.records(), 1, "a passing landing writes a record")

	key := green.Key{
		Tree:    g.git(g.common, "rev-parse", g.landedFields("a")[queue.FieldHead]+"^{tree}"),
		BaseTip: g.landedFields("a")[queue.FieldBaseBefore],
		Gates:   green.GatesHash(g.config().Gates),
	}
	rec, ok, err := green.Open(g.common).Read(key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, green.PhaseLand, rec.Phase)
	assert.Equal(t, "a", rec.Task)
}

func TestLandShadowAlwaysRunsAndJournalsWouldReuse(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "shadow", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.addTask("b", map[string]string{"b.txt": "b\n"})
	require.True(t, g.verify("b").Green)
	g.queueAt("a", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	g.queueAt("b", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))

	// a lands first and moves the base, so the record of b cannot match; the next land of b is a fresh key.
	out := g.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, 3, g.runs(), "shadow runs the gates for every landing")
	assert.Equal(t, "false", g.landedFields("a")[fieldWouldReuse])
	assert.Equal(t, "false", g.landedFields("b")[fieldWouldReuse], "base moved under the record of b")
	assert.Empty(t, g.landedFields("a")[fieldGates])
}

func TestLandShadowWouldReuseTrue(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "shadow", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	require.True(t, g.verify("a").Green)

	g.mustLand()

	assert.Equal(t, 2, g.runs(), "shadow runs the gates even with a record")
	assert.Equal(t, "true", g.landedFields("a")[fieldWouldReuse])
	assert.Empty(t, g.landedFields("a")[fieldGates])
}

func TestLandShadowRejectedEntryCarriesWouldReuse(t *testing.T) {
	t.Parallel()
	// The gate passes on the first run and fails on the second: a flaky gate that shadow mode must expose.
	g := newGreenEnv(t, "shadow", "")
	cfg := "base: main\nreuse_green: shadow\ngates:\n  - 'echo x >> " + g.counter + " && test $(wc -l < " + g.counter + ") -lt 2'\n"
	g.repo.Write(".collab.yaml", cfg)
	g.repo.Commit("flaky gate", ".collab.yaml")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	require.True(t, g.verify("a").Green)

	out := g.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateRejected, out[0].State)
	rejected := g.events(queue.EventRejected)
	require.Len(t, rejected, 1)
	assert.Equal(t, "true", rejected[0].Fields[fieldWouldReuse])
}

func TestLandOffNeverReadsOrWrites(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "off", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.addTask("b", map[string]string{"b.txt": "b\n"})
	require.True(t, g.verify("b").Green)
	before := g.records()
	require.Len(t, before, 1)
	g.queueAt("b", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	g.queueAt("a", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))

	out := g.mustLand()

	require.Len(t, out, 2)
	assert.Equal(t, 3, g.runs(), "off must not reuse the record of b")
	assert.Equal(t, before, g.records(), "off must not write a record")
	for _, id := range []string{"a", "b"} {
		fields := g.landedFields(id)
		assert.NotContains(t, fields, fieldGates)
		assert.NotContains(t, fields, fieldWouldReuse)
	}
}

func TestLandOffDefaultWithoutKey(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), counterName)
	e := newEnv(t, "base: main\ngates:\n  - 'echo x >> "+counter+"'\n", nil)
	e.addTask("a", map[string]string{"a.txt": "a\n"})
	e.mustLand()
	assert.NoDirExists(t, filepath.Join(e.common, "collab", "green"))
}

func TestGatesGetPhaseEnv(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "env.txt")
	cfg := "base: main\ngates:\n  - 'echo \"$COLLAB_PHASE $COLLAB_TASK $COLLAB_BASE_TIP $COLLAB_HEAD\" > " + out + "'\n"
	e := newEnv(t, cfg, nil)
	tk := e.addTask("a", map[string]string{"a.txt": "a\n"})
	read := func() []string {
		data, err := os.ReadFile(out) // #nosec G304 -- test path under t.TempDir
		require.NoError(t, err)
		return strings.Fields(string(data))
	}
	cfgParsed, err := config.Parse([]byte(cfg))
	require.NoError(t, err)

	t.Run("verify", func(t *testing.T) {
		baseTip := e.baseSHA()
		res, err := queue.Verify(context.Background(), queue.VerifyOptions{
			Git: e.opts.Git, Sh: e.opts.Sh, Reg: e.reg, Cfg: cfgParsed, Task: tk, Dir: tk.Worktree,
			CommonDir: e.common, BaseTip: baseTip, Phase: green.PhaseVerify,
		})
		require.NoError(t, err)
		require.True(t, res.Green, res.Detail)
		assert.Equal(t, []string{green.PhaseVerify, "a", baseTip, tk.SubmittedSHA}, read())
	})
	t.Run("land", func(t *testing.T) {
		baseTip := e.baseSHA()
		e.mustLand()
		assert.Equal(t, []string{green.PhaseLand, "a", baseTip, e.baseSHA()}, read())
	})
}

func TestLandingMarkerRecordsHead(t *testing.T) {
	t.Parallel()
	snap := filepath.Join(t.TempDir(), "snap.json")
	e := newEnv(t, "", nil)
	e.repo.Write(".collab.yaml", "base: main\ngates:\n  - 'cp "+queue.CurrentPath(e.common)+" "+snap+"'\n")
	e.repo.Commit("config", ".collab.yaml")
	e.addTask("t1", map[string]string{"a.txt": "a\n"})

	e.mustLand()

	data, err := os.ReadFile(snap) // #nosec G304 -- test path under t.TempDir
	require.NoError(t, err)
	var cur queue.Current
	require.NoError(t, json.Unmarshal(data, &cur))
	assert.Equal(t, e.baseSHA(), cur.Head, "the landed head is the head the marker named while the gates ran")
	assert.Equal(t, queue.PhaseGates, cur.Phase)
}

func TestLandPrunesOldRecords(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	store := green.Open(g.common)
	oldKey := green.Key{Tree: strings.Repeat("1", 40), BaseTip: strings.Repeat("2", 40), Gates: green.GatesHash([]string{"x"})}
	newKey := green.Key{Tree: strings.Repeat("3", 40), BaseTip: strings.Repeat("2", 40), Gates: green.GatesHash([]string{"x"})}
	require.NoError(t, store.Write(oldKey, green.Record{Task: "old"}))
	require.NoError(t, store.Write(newKey, green.Record{Task: "new"}))
	old := time.Now().Add(-green.MaxAge - time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(g.common, "collab", "green",
		oldKey.Tree+"-"+oldKey.BaseTip+"-"+oldKey.Gates), old, old))

	g.mustLand()

	has, err := store.Has(oldKey)
	require.NoError(t, err)
	assert.False(t, has, "an old record is pruned at the start of a land run")
	has, err = store.Has(newKey)
	require.NoError(t, err)
	assert.True(t, has)
}

func TestVerifyFailureWritesNothing(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "exit 1")
	g.addTask("a", map[string]string{"a.txt": "a\n"})

	res := g.verify("a")

	assert.False(t, res.Green)
	assert.Contains(t, res.Detail, "exit 1")
	assert.Empty(t, g.records())
	assert.Empty(t, g.events(green.EventVerified))
}

func TestVerifyJournalsEvent(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	tk := g.addTask("a", map[string]string{"a.txt": "a\n"})
	res := g.verify("a")
	require.True(t, res.Green)
	ev := g.events(green.EventVerified)
	require.Len(t, ev, 1)
	assert.Equal(t, "a", ev[0].Task)
	assert.Equal(t, tk.SubmittedSHA, ev[0].Fields[queue.FieldHead])
	assert.Equal(t, g.baseSHA(), ev[0].Fields[queue.FieldBaseTip])
	assert.Equal(t, green.PhaseVerify, ev[0].Fields[queue.FieldPhase])
	assert.Equal(t, tk.SubmittedSHA, res.Head)
}

func TestVerifyRejectsFindings(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	g.opts.Checks = nil
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	opts := g.verifyOpts("a", green.PhaseVerify)
	opts.Checks = []check.Check{&fakeCheck{name: "guard", findings: []check.Finding{{Check: "guard", Path: "a.txt", Detail: "bad"}}}}

	res, err := queue.Verify(context.Background(), opts)

	require.NoError(t, err)
	assert.False(t, res.Green)
	assert.Contains(t, res.Detail, "bad")
	assert.Zero(t, g.runs(), "gates must not run after a blocking finding")
	assert.Empty(t, g.records())
}

// markLanding writes the landing marker of task, with head as the head it lands at.
func (g *greenEnv) markLanding(task, head string) {
	g.t.Helper()
	path := queue.CurrentPath(g.common)
	require.NoError(g.t, os.MkdirAll(filepath.Dir(path), dirMode))
	data, err := json.Marshal(queue.Current{Task: task, Phase: queue.PhaseGates, PID: os.Getpid(), Head: head, Started: time.Now()})
	require.NoError(g.t, err)
	require.NoError(g.t, os.WriteFile(path, data, fileMode))
}

func (g *greenEnv) ahead(id string) (queue.AheadResult, error) {
	g.t.Helper()
	o := g.verifyOpts(id, green.PhaseAhead)
	return queue.VerifyAhead(context.Background(), o)
}

func TestVerifyAheadThenLandingAheadLands(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	a := g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.addTask("b", map[string]string{"b.txt": "b\n"})
	g.setTask("b", func(t *registry.Task) { t.State = registry.StateActive })
	g.markLanding("a", a.SubmittedSHA)

	res, err := g.ahead("b")

	require.NoError(t, err)
	require.True(t, res.Green, res.Detail)
	assert.Equal(t, a.SubmittedSHA, res.BaseTip, "the record is keyed on the marker head")
	assert.Equal(t, 1, g.runs())
	g.requireNoLandDirs()
	require.Len(t, g.records(), 1)

	// a lands: the base moves to exactly the marker head.
	g.git(g.repo.Dir, "merge", "--ff-only", a.SubmittedSHA)
	require.NoError(t, os.Remove(queue.CurrentPath(g.common)))
	g.setTask("a", func(t *registry.Task) { t.State = registry.StateLanded })
	g.setTask("b", func(t *registry.Task) { t.State = registry.StateQueued })

	out := g.mustLand()

	require.Len(t, out, 1)
	assert.Equal(t, registry.StateLanded, out[0].State)
	assert.Equal(t, 1, g.runs(), "b must reuse the record made ahead")
	assert.Equal(t, gatesReused, g.landedFields("b")[fieldGates])
}

func TestVerifyAheadRecordNeverMatchesWhenLandingAheadFails(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	a := g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.addTask("b", map[string]string{"b.txt": "b\n"})
	g.setTask("b", func(t *registry.Task) { t.State = registry.StateActive })
	g.markLanding("a", a.SubmittedSHA)
	res, err := g.ahead("b")
	require.NoError(t, err)
	require.True(t, res.Green, res.Detail)

	// a is rejected: the base never reaches the marker head, so the record names a base tip that never exists.
	require.NoError(t, os.Remove(queue.CurrentPath(g.common)))
	g.setTask("a", func(t *registry.Task) { t.State = registry.StateRejected })
	g.setTask("b", func(t *registry.Task) { t.State = registry.StateQueued })
	require.NotEqual(t, g.baseSHA(), a.SubmittedSHA)

	g.mustLand()

	assert.Equal(t, 2, g.runs(), "b must run its gates")
	assert.Empty(t, g.landedFields("b")[fieldGates])
}

func TestVerifyAheadGateEnv(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "env.txt")
	cfg := "base: main\ngates:\n  - 'echo \"$COLLAB_PHASE $COLLAB_TASK $COLLAB_BASE_TIP\" > " + out + "'\n"
	e := newEnv(t, cfg, nil)
	a := e.addTask("a", map[string]string{"a.txt": "a\n"})
	e.addTask("b", map[string]string{"b.txt": "b\n"})
	g := &greenEnv{env: e}
	g.markLanding("a", a.SubmittedSHA)

	res, err := g.ahead("b")

	require.NoError(t, err)
	require.True(t, res.Green, res.Detail)
	data, err := os.ReadFile(out) // #nosec G304 -- test path under t.TempDir
	require.NoError(t, err)
	assert.Equal(t, []string{green.PhaseAhead, "b", a.SubmittedSHA}, strings.Fields(string(data)))
}

func TestVerifyAheadConflict(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	g.commitOnMain("seed shared", map[string]string{"shared.txt": "base\n"})
	a := g.addTask("a", map[string]string{"shared.txt": "from a\n"})
	g.addTask("b", map[string]string{"shared.txt": "from b\n"})
	g.markLanding("a", a.SubmittedSHA)

	res, err := g.ahead("b")

	require.NoError(t, err)
	assert.False(t, res.Green)
	assert.True(t, res.Conflict)
	assert.Contains(t, res.Detail, "conflicts with the landing in progress")
	assert.Zero(t, g.runs())
	assert.Empty(t, g.records())
	g.requireNoLandDirs()
}

func TestVerifyAheadGateFailureCleansUp(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "exit 1")
	a := g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.addTask("b", map[string]string{"b.txt": "b\n"})
	g.markLanding("a", a.SubmittedSHA)

	res, err := g.ahead("b")

	require.NoError(t, err)
	assert.False(t, res.Green)
	assert.Empty(t, g.records())
	g.requireNoLandDirs()
}

func TestVerifyAheadNeedsALandingHead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		want  error
		setup func(g *greenEnv)
		name  string
	}{
		{name: "no marker", want: queue.ErrNoLanding, setup: func(*greenEnv) {}},
		{name: "marker without head", want: queue.ErrNoLandingHead, setup: func(g *greenEnv) { g.markLanding("a", "") }},
		{name: "own landing", want: queue.ErrOwnLanding, setup: func(g *greenEnv) { g.markLanding("b", strings.Repeat("a", 40)) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGreenEnv(t, "on", "")
			g.addTask("b", map[string]string{"b.txt": "b\n"})
			tc.setup(g)
			_, err := g.ahead("b")
			require.ErrorIs(t, err, tc.want)
			assert.Zero(t, g.runs())
			g.requireNoLandDirs()
		})
	}
}

func TestVerifyAheadKeepsLandingTreeOfTaskNamedAheadX(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	a := g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.addTask("x", map[string]string{"x.txt": "x\n"})
	g.markLanding("a", a.SubmittedSHA)
	landTree := filepath.Join(queue.LandRoot(g.common), "ahead-x")
	require.NoError(t, os.MkdirAll(landTree, dirMode))

	res, err := g.ahead("x")

	require.NoError(t, err)
	assert.True(t, res.Green, res.Detail)
	assert.DirExists(t, landTree, "verify-ahead of x must not touch the landing tree of task ahead-x")
}

// lockGreenDir makes the record directory refuse new files.
func (g *greenEnv) lockGreenDir() {
	g.t.Helper()
	if os.Geteuid() == 0 {
		g.t.Skip("root ignores directory permissions")
	}
	dir := filepath.Join(g.common, "collab", "green")
	require.NoError(g.t, os.MkdirAll(dir, dirMode))
	require.NoError(g.t, os.Chmod(dir, 0o500))         // #nosec G302 -- test needs an unwritable dir
	g.t.Cleanup(func() { _ = os.Chmod(dir, dirMode) }) // #nosec G302 -- restore so TempDir can clean up
}

func TestLandWarnsWhenRecordWriteFails(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"on", "shadow"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			g := newGreenEnv(t, mode, "")
			g.addTask("a", map[string]string{"a.txt": "a\n"})
			g.addTask("b", map[string]string{"b.txt": "b\n"})
			g.queueAt("a", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			g.queueAt("b", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
			g.lockGreenDir()

			out := g.mustLand()

			require.Len(t, out, 2, "a failed record write must not stop the run")
			for _, o := range out {
				assert.Equal(t, registry.StateLanded, o.State, o.Detail)
				assert.Contains(t, o.Detail, "green record not written", "the operator sees the failed write in the outcome")
			}
			assert.Contains(t, g.landedFields("a")[queue.FieldGreenWrite], "write green record")
			assert.Contains(t, g.landedFields("b")[queue.FieldGreenWrite], "write green record")
		})
	}
}

func TestVerifyFailsWhenRecordWriteFails(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.lockGreenDir()

	_, err := queue.Verify(context.Background(), g.verifyOpts("a", green.PhaseVerify))

	require.ErrorContains(t, err, "write green record")
}

func TestLandReuseFlagDoesNotLeakToNextTask(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.addTask("b", map[string]string{"b.txt": "b\n"})
	require.True(t, g.verify("a").Green)
	g.queueAt("a", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	g.queueAt("b", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))

	g.mustLand()

	assert.Equal(t, gatesReused, g.landedFields("a")[fieldGates])
	assert.NotContains(t, g.landedFields("b"), fieldGates, "b ran its own gates")
}

func TestVerifyAheadNeedsALiveLanding(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	a := g.addTask("a", map[string]string{"a.txt": "a\n"})
	g.addTask("b", map[string]string{"b.txt": "b\n"})
	dead := exec.Command("true")
	require.NoError(t, dead.Run())
	path := queue.CurrentPath(g.common)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), dirMode))
	data, err := json.Marshal(queue.Current{Task: "a", Phase: queue.PhaseGates, PID: dead.Process.Pid, Head: a.SubmittedSHA, Started: time.Now()})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, fileMode))

	_, err = g.ahead("b")

	require.ErrorIs(t, err, queue.ErrNoLanding)
	assert.Zero(t, g.runs())
	g.requireNoLandDirs()
}

func TestReusedGatesReplaceTheOldGateLog(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	res := g.verify("a")
	require.True(t, res.Green, res.Detail)
	logPath := filepath.Join(g.common, "collab", "logs", "a.log")
	require.NoError(t, os.MkdirAll(filepath.Dir(logPath), dirMode))
	require.NoError(t, os.WriteFile(logPath, []byte("== gate 1/1: old landing ==\nstale\n"), fileMode))

	g.mustLand()

	log, err := os.ReadFile(logPath) // #nosec G304 -- test path under t.TempDir
	require.NoError(t, err)
	assert.Equal(t, "gates reused (green record "+res.Key.Tree[:8]+")\n", string(log))
}

func TestLandPruneOnlyWhenReuseIsOn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mode   string
		pruned bool
	}{{"off", false}, {"shadow", true}, {"on", true}}
	for _, tc := range tests {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			g := newGreenEnv(t, tc.mode, "")
			g.addTask("a", map[string]string{"a.txt": "a\n"})
			store := green.Open(g.common)
			key := green.Key{Tree: strings.Repeat("1", 40), BaseTip: strings.Repeat("2", 40), Gates: green.GatesHash([]string{"x"})}
			require.NoError(t, store.Write(key, green.Record{Task: "old"}))
			old := time.Now().Add(-green.MaxAge - time.Hour)
			require.NoError(t, os.Chtimes(filepath.Join(g.common, "collab", "green", key.Tree+"-"+key.BaseTip+"-"+key.Gates), old, old))

			g.mustLand()

			has, err := store.Has(key)
			require.NoError(t, err)
			assert.Equal(t, !tc.pruned, has)
		})
	}
}
func TestVerifyIgnoresFilesOnlyTheTaskWorktreeHas(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "test -f .env")
	a := g.addTask("a", map[string]string{".gitignore": ".env\n", "a.txt": "a\n"})
	require.NoError(t, os.WriteFile(filepath.Join(a.Worktree, ".env"), []byte("k=v\n"), fileMode))
	require.Empty(t, g.git(a.Worktree, "status", "--porcelain", "--untracked-files=all"), "the file is ignored")

	res := g.verify("a")

	assert.False(t, res.Green, "the gate must run on a clean checkout of the head")
	assert.Empty(t, g.records())
	assert.Empty(t, g.events(green.EventVerified))
	g.requireNoLandDirs()
}

func TestVerifyRemovesItsTreeWhenCancelled(t *testing.T) {
	t.Parallel()
	g := newGreenEnv(t, "on", "")
	g.addTask("a", map[string]string{"a.txt": "a\n"})
	ctx, cancel := context.WithCancel(context.Background())
	o := g.verifyOpts("a", green.PhaseVerify)
	o.OnGate = func(queue.GateStart) { cancel() }

	_, err := queue.Verify(ctx, o)

	require.Error(t, err)
	assert.Empty(t, g.records())
	g.requireNoLandDirs()
}
