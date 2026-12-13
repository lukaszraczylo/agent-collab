package queue_test

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/green"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	fieldWouldReuseWhy = "would_reuse_why"
	fieldReasonClass   = "reason_class"
	fieldOldTip        = "old_tip"
	fieldNewTip        = "new_tip"
	fieldCause         = "cause"
	fieldBaseMismatch  = "base_mismatch"
	sha40              = "cccccccccccccccccccccccccccccccccccccccc"
)

func TestLandJournalsWouldReuseWhy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		mode      string
		gatesOf   func(g *greenEnv) []string
		tip       string
		wantWhy   string
		wantWould string
	}{
		{"shadow without record", "shadow", nil, "", green.MissNoRecord, "false"},
		{"shadow base moved", "shadow", func(g *greenEnv) []string { return []string{g.gate} }, sha40, green.MissBaseMoved, "false"},
		{"shadow gates changed", "shadow", func(*greenEnv) []string { return []string{"other"} }, "tip", green.MissGatesChanged, "false"},
		{"on without record", "on", nil, "", green.MissNoRecord, ""},
		{"on gates changed", "on", func(*greenEnv) []string { return []string{"other"} }, "tip", green.MissGatesChanged, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGreenEnv(t, tc.mode, "")
			task := g.addTask("a", map[string]string{"a.txt": "a\n"})
			if tc.gatesOf != nil {
				tip := tc.tip
				if tip == "tip" {
					tip = g.baseSHA()
				}
				tree := g.git(g.common, "rev-parse", task.SubmittedSHA+"^{tree}")
				key := green.Key{Tree: tree, BaseTip: tip, Gates: green.GatesHash(tc.gatesOf(g))}
				require.NoError(t, green.Open(g.common).Write(key, green.Record{At: time.Now(), Task: "a"}))
			}

			g.mustLand()

			f := g.landedFields("a")
			assert.Equal(t, tc.wantWhy, f[fieldWouldReuseWhy])
			assert.Equal(t, tc.wantWould, f[fieldWouldReuse])
		})
	}
	t.Run("a hit carries no reason", func(t *testing.T) {
		t.Parallel()
		g := newGreenEnv(t, "shadow", "")
		g.addTask("a", map[string]string{"a.txt": "a\n"})
		require.True(t, g.verify("a").Green)
		g.mustLand()
		assert.NotContains(t, g.landedFields("a"), fieldWouldReuseWhy)
	})
	t.Run("a rejected landing carries the reason", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "base: main\nreuse_green: shadow\ngates:\n  - 'exit 1'\n", nil)
		e.addTask("a", map[string]string{"a.txt": "a\n"})
		e.mustLand()
		rejected := e.events(queue.EventRejected)
		require.Len(t, rejected, 1)
		assert.Equal(t, green.MissNoRecord, rejected[0].Fields[fieldWouldReuseWhy])
	})
}

func seconds(t *testing.T, f map[string]string, key string) float64 {
	t.Helper()
	raw, ok := f[key]
	require.True(t, ok, "field %s missing in %v", key, f)
	v, err := strconv.ParseFloat(raw, 64)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, v, 0.0)
	return v
}

func TestLandedEntryCarriesTimings(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "base: main\ngates:\n  - 'true'\n", nil)
	e.addTask("a", map[string]string{"a.txt": "a\n"})

	out := e.mustLand()

	require.Len(t, out, 1)
	ev := e.events(queue.EventLanded)
	require.Len(t, ev, 1)
	for _, key := range []string{"lock_wait_s", "rebase_s", "gate_s", "merge_s"} {
		seconds(t, ev[0].Fields, key)
	}
	assert.NotEmpty(t, out[0].Timing)
}

func TestRejectedEntryCarriesClassAndReason(t *testing.T) {
	t.Parallel()
	blocking := &fakeCheck{name: "guard", findings: []check.Finding{{Check: "guard", Path: "a.txt", Detail: "bad"}}}
	tests := []struct {
		name       string
		cfg        string
		class      string
		reason     string // prefix of a reason that ends in a duration
		wantReason string
		checks     []check.Check
		wantGateS  bool
	}{
		{name: "gate exit", cfg: "base: main\ngates:\n  - 'exit 3'\n", class: "test", reason: "gate failed: exit 3, ", wantGateS: true},
		{name: "gate timeout", cfg: "base: main\ngate_timeout: 1s\ngates:\n  - 'sleep 30'\n", class: "timeout", reason: "gate timed out: sleep 30, ", wantGateS: true},
		{name: "blocking finding", cfg: plainCfg, checks: []check.Check{blocking}, class: "check", wantReason: "check failed: guard"},
		{name: "check cannot run", cfg: plainCfg, checks: []check.Check{&fakeCheck{name: "guard", err: errors.New("boom")}}, class: "infra", wantReason: "check guard could not run"},
		{name: "base without config", cfg: "", class: "check", wantReason: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, tc.cfg, nil)
			e.opts.Checks = tc.checks
			e.addTask("a", map[string]string{"a.txt": "a\n"})

			out := e.mustLand()

			require.Len(t, out, 1)
			require.Equal(t, registry.StateRejected, out[0].State)
			rej := e.events(queue.EventRejected)
			require.Len(t, rej, 1)
			f := rej[0].Fields
			assert.Equal(t, tc.class, f[fieldReasonClass])
			assert.Equal(t, tc.class, out[0].Class)
			assert.Equal(t, f[queue.FieldReason], out[0].Reason)
			assert.NotContains(t, f[queue.FieldReason], "\n", "reason is one line")
			switch {
			case tc.reason != "":
				assert.True(t, strings.HasPrefix(f[queue.FieldReason], tc.reason), f[queue.FieldReason])
				assert.True(t, strings.HasSuffix(f[queue.FieldReason], "s"), f[queue.FieldReason])
			case tc.wantReason != "":
				assert.Equal(t, tc.wantReason, f[queue.FieldReason])
			default:
				assert.NotEmpty(t, f[queue.FieldReason])
			}
			if tc.wantGateS {
				seconds(t, f, "gate_s")
			}
		})
	}
}

func TestBouncedEntryNamesCause(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(e *env, task registry.Task)
		cause  string
	}{
		{"new commit", func(e *env, task registry.Task) {
			e.commitIn(task.Worktree, "late", map[string]string{"late.txt": "l\n"})
		}, "commit"},
		{"rewritten branch", func(e *env, task registry.Task) {
			e.git(task.Worktree, "commit", "--amend", "-m", "rewritten")
		}, "rewrite"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, plainCfg, nil)
			task := e.addTask("t1", map[string]string{"a.txt": "a\n"})
			tc.mutate(e, task)
			tip := e.git(task.Worktree, "rev-parse", "HEAD")

			out := e.mustLand()

			require.Len(t, out, 1)
			ev := e.events(queue.EventBounced)
			require.Len(t, ev, 1)
			assert.Equal(t, task.SubmittedSHA, ev[0].Fields[fieldOldTip])
			assert.Equal(t, tip, ev[0].Fields[fieldNewTip])
			assert.Equal(t, tc.cause, ev[0].Fields[fieldCause])
			assert.Equal(t, tc.cause, out[0].Class)
			want := "branch tip moved " + task.SubmittedSHA[:8] + ".." + tip[:8] +
				" after submit; run collab sync, re-run the gate, then collab submit"
			assert.Equal(t, want, ev[0].Fields[queue.FieldReason])
			assert.Equal(t, want, out[0].Detail)
		})
	}
	t.Run("dirty worktree", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		task := e.addTask("t1", map[string]string{"a.txt": "a\n"})
		require.NoError(t, os.WriteFile(filepath.Join(task.Worktree, "a.txt"), []byte("edited\n"), fileMode))

		out := e.mustLand()

		require.Len(t, out, 1)
		ev := e.events(queue.EventBounced)
		require.Len(t, ev, 1)
		assert.Equal(t, "dirty", ev[0].Fields[fieldCause])
		assert.Equal(t, task.SubmittedSHA, ev[0].Fields[fieldOldTip])
		assert.Equal(t, task.SubmittedSHA, ev[0].Fields[fieldNewTip])
	})
}

func TestGuardBaseIsTheOlderOfStoredAndComputed(t *testing.T) {
	t.Parallel()
	t.Run("stored base newer than the real fork point", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		task := e.addTask("t1", map[string]string{"a.txt": "a\n"})
		moved := e.commitOnMain("landed work", map[string]string{"m.txt": "m\n"})
		e.setTask("t1", func(tk *registry.Task) { tk.BaseSHA = moved })
		fc := &fakeCheck{name: "guard"}
		e.opts.Checks = []check.Check{fc}

		e.mustLand()

		require.Len(t, fc.seen, 1)
		assert.Equal(t, task.BaseSHA, fc.seen[0].BaseSHA, "the guard window widens back to the fork point")
		ev := e.events(queue.EventLanded)
		require.Len(t, ev, 1)
		assert.Equal(t, moved+".."+task.BaseSHA, ev[0].Fields[fieldBaseMismatch])
	})
	t.Run("stored base older than the fork point", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		old := e.baseSHA()
		moved := e.commitOnMain("landed work", map[string]string{"m.txt": "m\n"})
		task := e.addTask("t1", map[string]string{"a.txt": "a\n"})
		e.setTask("t1", func(tk *registry.Task) { tk.BaseSHA = old })
		fc := &fakeCheck{name: "guard"}
		e.opts.Checks = []check.Check{fc}

		e.mustLand()

		require.NotEmpty(t, task.ID)
		require.Len(t, fc.seen, 1)
		assert.Equal(t, old, fc.seen[0].BaseSHA, "the older stored base stays")
		ev := e.events(queue.EventLanded)
		require.Len(t, ev, 1)
		assert.Equal(t, old+".."+moved, ev[0].Fields[fieldBaseMismatch])
	})
	t.Run("equal bases journal nothing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		e.mustLand()
		assert.NotContains(t, e.events(queue.EventLanded)[0].Fields, fieldBaseMismatch)
	})
	t.Run("stored base that git cannot resolve", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		task := e.addTask("t1", map[string]string{"a.txt": "a\n"})
		e.setTask("t1", func(tk *registry.Task) { tk.BaseSHA = sha40 })
		fc := &fakeCheck{name: "guard"}
		e.opts.Checks = []check.Check{fc}

		e.mustLand()

		require.Len(t, fc.seen, 1)
		assert.Equal(t, task.BaseSHA, fc.seen[0].BaseSHA)
		assert.Equal(t, sha40+".."+task.BaseSHA, e.events(queue.EventLanded)[0].Fields[fieldBaseMismatch])
	})
	t.Run("a rejection carries the mismatch", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, plainCfg, nil)
		e.addTask("t1", map[string]string{"a.txt": "a\n"})
		moved := e.commitOnMain("landed work", map[string]string{"m.txt": "m\n"})
		e.setTask("t1", func(tk *registry.Task) { tk.BaseSHA = moved })
		e.opts.Checks = []check.Check{&fakeCheck{name: "guard", findings: []check.Finding{{Check: "guard", Path: "a.txt", Detail: "bad"}}}}
		e.mustLand()
		rej := e.events(queue.EventRejected)
		require.Len(t, rej, 1)
		assert.Contains(t, rej[0].Fields[fieldBaseMismatch], moved+"..")
	})
}
