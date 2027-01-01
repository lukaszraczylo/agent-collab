package audit_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/audit"
	"github.com/lukaszraczylo/agent-collab/internal/cmdx"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

const plainConfig = "base: main\n"

// countingGit counts the history queries that audit runs.
type countingGit struct {
	gitx.Runner
	logs, revLists atomic.Int64
}

func (c *countingGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	switch args[0] {
	case "log":
		c.logs.Add(1)
	case "rev-list":
		c.revLists.Add(1)
	}
	return c.Runner.Run(ctx, dir, args...)
}

type fixture struct {
	*testrepo.Repo
	reg    *registry.FS
	counts *countingGit
	common string
}

func newFixture(t *testing.T, cfg string, files map[string]string) *fixture {
	t.Helper()
	r := testrepo.New(t)
	r.Write(".collab.yaml", cfg)
	paths := []string{".collab.yaml"}
	for p, c := range files {
		r.Write(p, c)
		paths = append(paths, p)
	}
	r.Commit("enable collab", paths...)
	repo, err := gitx.Discover(context.Background(), r.Git, r.Dir)
	require.NoError(t, err)
	return &fixture{Repo: r, reg: registry.NewFS(repo.CommonDir), common: repo.CommonDir, counts: &countingGit{Runner: r.Git}}
}

func (f *fixture) deps() task.Deps {
	return task.Deps{Git: f.Git, Reg: testrepo.Patient{FS: f.reg}}
}

func (f *fixture) start(t *testing.T, id string) string {
	t.Helper()
	tk, err := task.Start(context.Background(), f.deps(), f.Dir, task.StartInput{ID: id, Owner: "tester", Scope: []string{"pkg/" + id}})
	require.NoError(t, err)
	return tk.Worktree
}

func (f *fixture) work(wt, id, content string) {
	f.Write(".worktrees/"+id+"/pkg/"+id+"/x.go", content)
	f.RunIn(wt, "add", "pkg/"+id+"/x.go")
	f.RunIn(wt, "commit", "-m", id+" work")
}

func (f *fixture) land(t *testing.T) {
	t.Helper()
	out, err := queue.Land(context.Background(), f.Dir, queue.Options{Git: f.Git, Sh: cmdx.Sh{Env: f.Env}, Reg: testrepo.Patient{FS: f.reg}})
	require.NoError(t, err)
	for _, o := range out {
		require.Equal(t, registry.StateLanded, o.State, o.Detail)
	}
}

func (f *fixture) submit(t *testing.T, wt string) {
	t.Helper()
	_, err := task.Submit(context.Background(), f.deps(), wt, task.SubmitInput{})
	require.NoError(t, err)
}

func (f *fixture) audit(t *testing.T) []audit.Commit {
	t.Helper()
	tasks, err := f.reg.List()
	require.NoError(t, err)
	entries, err := f.reg.Entries()
	require.NoError(t, err)
	got, err := audit.Unjournalled(context.Background(), f.counts, f.common, tasks, entries)
	require.NoError(t, err)
	return got
}

func TestUnjournalledReports(t *testing.T) {
	t.Parallel()
	tests := []struct {
		setup func(t *testing.T, f *fixture) []audit.Commit
		name  string
	}{
		{
			name: "direct commit on the base",
			setup: func(t *testing.T, f *fixture) []audit.Commit {
				f.start(t, "a")
				f.Write("other.txt", "o\n")
				sha := f.Commit("sneaky direct", "other.txt")
				return []audit.Commit{{SHA: sha, Subject: "sneaky direct"}}
			},
		},
		{
			name: "manual merge commit is flagged",
			setup: func(t *testing.T, f *fixture) []audit.Commit {
				f.start(t, "a")
				f.Run("checkout", "-q", "-b", "side")
				f.Write("side.txt", "s\n")
				f.Commit("side work", "side.txt")
				f.Run("checkout", "-q", "main")
				f.Run("merge", "--no-ff", "-m", "manual merge", "side")
				return []audit.Commit{{SHA: f.Run("rev-parse", "main"), Subject: "manual merge", Merge: true}}
			},
		},
		{
			name: "fast-forward merge of a task branch by hand",
			setup: func(t *testing.T, f *fixture) []audit.Commit {
				wt := f.start(t, "a")
				f.work(wt, "a", "package a\n")
				f.Run("merge", "--ff-only", "agent/a")
				return []audit.Commit{{SHA: f.Run("rev-parse", "main"), Subject: "a work"}}
			},
		},
		{
			name: "commit made after a landing is still reported once",
			setup: func(t *testing.T, f *fixture) []audit.Commit {
				wtA := f.start(t, "a")
				f.start(t, "b")
				f.start(t, "c")
				f.work(wtA, "a", "package a\n")
				f.submit(t, wtA)
				f.land(t)
				f.Write("other.txt", "o\n")
				sha := f.Commit("late direct", "other.txt")
				return []audit.Commit{{SHA: sha, Subject: "late direct"}}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, plainConfig, nil)
			want := tc.setup(t, f)
			assert.Equal(t, want, f.audit(t))
		})
	}
}

func TestUnjournalledIgnores(t *testing.T) {
	t.Parallel()
	genCfg := "base: main\ngenerated:\n  - path: gen.txt\n    regenerate: \"echo changed > gen.txt\"\n"
	tests := []struct {
		setup func(t *testing.T, f *fixture)
		name  string
		cfg   string
	}{
		{
			name: "commit before the task started",
			setup: func(t *testing.T, f *fixture) {
				f.Write("early.txt", "e\n")
				f.Commit("before any task", "early.txt")
				f.start(t, "a")
			},
		},
		{
			name: "no live tasks",
			setup: func(t *testing.T, f *fixture) {
				f.Write("other.txt", "o\n")
				f.Commit("direct, nobody live", "other.txt")
			},
		},
		{
			name: "landing through the queue",
			setup: func(t *testing.T, f *fixture) {
				wtA := f.start(t, "a")
				f.start(t, "b")
				f.work(wtA, "a", "package a\n")
				f.submit(t, wtA)
				f.land(t)
			},
		},
		{
			name: "landing that regenerates a file",
			cfg:  genCfg,
			setup: func(t *testing.T, f *fixture) {
				wtA := f.start(t, "a")
				f.start(t, "b")
				f.work(wtA, "a", "package a\n")
				f.submit(t, wtA)
				f.land(t)
				require.Equal(t, "chore: regenerate gen.txt", f.Run("log", "-1", "--format=%s", "main"))
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := plainConfig
			var files map[string]string
			if tc.cfg != "" {
				cfg, files = tc.cfg, map[string]string{"gen.txt": "g\n"}
			}
			f := newFixture(t, cfg, files)
			tc.setup(t, f)
			assert.Empty(t, f.audit(t))
		})
	}
}

func TestUnjournalledCostIsBounded(t *testing.T) {
	t.Parallel()
	f := newFixture(t, plainConfig, nil)
	wtA := f.start(t, "a")
	f.start(t, "b")
	f.start(t, "c")
	f.work(wtA, "a", "package a\n")
	f.submit(t, wtA)
	f.land(t)
	f.start(t, "d")

	assert.Empty(t, f.audit(t))

	assert.EqualValues(t, 2, f.counts.logs.Load(), "one log for each base commit that live tasks started at")
	assert.EqualValues(t, 1, f.counts.revLists.Load(), "one rev-list per landed range, shared by the tasks")
}

func TestUnjournalledReportsSharedCommitOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t, plainConfig, nil)
	f.start(t, "a")
	f.start(t, "b")
	f.Write("other.txt", "o\n")
	f.Commit("direct", "other.txt")

	assert.Len(t, f.audit(t), 1)
}

func TestUnjournalledJournalEntries(t *testing.T) {
	t.Parallel()
	t.Run("a landing intent covers the commit", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, plainConfig, nil)
		f.start(t, "a")
		before := f.Run("rev-parse", "main")
		f.Write("other.txt", "o\n")
		head := f.Commit("by an interrupted landing", "other.txt")
		require.NoError(t, f.reg.Journal(registry.Entry{Event: queue.EventLandingIntent, Task: "x", Fields: map[string]string{
			queue.FieldBaseBefore: before, queue.FieldHead: head, queue.FieldSubmitted: head,
		}}))

		assert.Empty(t, f.audit(t))
	})
	t.Run("a no-op landing covers nothing", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, plainConfig, nil)
		f.start(t, "a")
		f.Write("other.txt", "o\n")
		sha := f.Commit("direct", "other.txt")
		require.NoError(t, f.reg.Journal(registry.Entry{Event: queue.EventLanded, Task: "x", Fields: map[string]string{
			queue.FieldBaseBefore: sha, queue.FieldHead: sha,
		}}))

		got := f.audit(t)

		require.Len(t, got, 1)
		assert.Equal(t, sha, got[0].SHA)
		assert.EqualValues(t, 0, f.counts.revLists.Load())
	})
	t.Run("a journal field that is not a sha is ignored", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, plainConfig, nil)
		f.start(t, "a")
		f.Write("other.txt", "o\n")
		f.Commit("direct", "other.txt")
		require.NoError(t, f.reg.Journal(registry.Entry{Event: queue.EventLanded, Task: "x", Fields: map[string]string{
			queue.FieldBaseBefore: "--output=evil", queue.FieldHead: "main",
		}}))

		assert.Len(t, f.audit(t), 1)
		assert.EqualValues(t, 0, f.counts.revLists.Load())
	})
}
