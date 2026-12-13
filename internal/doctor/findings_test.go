package doctor_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/doctor"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

func (f *fixture) find(t *testing.T, kind string, opts ...doctor.Option) []doctor.Finding {
	t.Helper()
	var out []doctor.Finding
	for _, x := range f.inspect(t, opts...) {
		if x.Kind == kind {
			out = append(out, x)
		}
	}
	return out
}

func TestInspectUnjournalledCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.start(t, "a")
	f.Write("other.txt", "o\n")
	sha := f.Commit("direct commit", "other.txt")

	got := f.inspect(t)

	require.Equal(t, []string{doctor.KindUnjournalled}, kinds(got))
	assert.Equal(t, sha, got[0].Subject)
	assert.Contains(t, got[0].Detail, "direct commit")
	assert.NotContains(t, got[0].Detail, "merge commit")
	assert.Equal(t, "inspect with `git show "+sha+"`; the commit skipped the landing checks", doctor.Remedy(got[0]))
}

func TestInspectUnjournalledMergeCommitIsFlagged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.start(t, "a")
	f.Run("checkout", "-q", "-b", "side")
	f.Write("side.txt", "s\n")
	f.Commit("side work", "side.txt")
	f.Run("checkout", "-q", "main")
	f.Run("merge", "--no-ff", "-m", "manual merge", "side")

	got := f.find(t, doctor.KindUnjournalled)

	require.Len(t, got, 1)
	assert.Contains(t, got[0].Detail, "merge commit")
}

// submitted starts task id with one commit and queues it; it returns the submitted sha.
func (f *fixture) submitted(t *testing.T, id string) string {
	t.Helper()
	tk := f.start(t, id)
	f.commit(t, id)
	got, err := task.Submit(context.Background(), task.Deps{Git: f.Git, Reg: f.reg}, tk.Worktree, task.SubmitInput{})
	require.NoError(t, err)
	return got.SubmittedSHA
}

func (f *fixture) journal(t *testing.T, event, id string, fields map[string]string) {
	t.Helper()
	require.NoError(t, f.reg.Journal(registry.Entry{Event: event, Task: id, Fields: fields}))
}

func TestInspectLandingInterrupted(t *testing.T) {
	t.Parallel()
	tests := []struct {
		setup func(t *testing.T, f *fixture, sha, before string)
		name  string
		want  bool
	}{
		{
			name: "fast-forward done, no landed entry",
			setup: func(t *testing.T, f *fixture, sha, before string) {
				f.Run("merge", "--ff-only", "agent/a")
				f.journal(t, queue.EventLandingIntent, "a", map[string]string{queue.FieldSubmitted: sha, queue.FieldHead: sha, queue.FieldBaseBefore: before})
			},
			want: true,
		},
		{
			name: "base moved on past the head",
			setup: func(t *testing.T, f *fixture, sha, before string) {
				f.Run("merge", "--ff-only", "agent/a")
				f.journal(t, queue.EventLandingIntent, "a", map[string]string{queue.FieldSubmitted: sha, queue.FieldHead: sha, queue.FieldBaseBefore: before})
				f.Write("later.txt", "l\n")
				f.Commit("later", "later.txt")
			},
			want: true,
		},
		{
			name: "intent before the fast-forward",
			setup: func(t *testing.T, f *fixture, sha, before string) {
				f.journal(t, queue.EventLandingIntent, "a", map[string]string{queue.FieldSubmitted: sha, queue.FieldHead: sha, queue.FieldBaseBefore: before})
			},
		},
		{
			name: "landed entry follows the intent",
			setup: func(t *testing.T, f *fixture, sha, before string) {
				f.Run("merge", "--ff-only", "agent/a")
				f.journal(t, queue.EventLandingIntent, "a", map[string]string{queue.FieldSubmitted: sha, queue.FieldHead: sha, queue.FieldBaseBefore: before})
				f.journal(t, queue.EventLanded, "a", map[string]string{queue.FieldHead: sha, queue.FieldBaseBefore: before})
			},
		},
		{
			name: "intent for an older submitted sha",
			setup: func(t *testing.T, f *fixture, sha, before string) {
				f.Run("merge", "--ff-only", "agent/a")
				f.journal(t, queue.EventLandingIntent, "a", map[string]string{queue.FieldSubmitted: before, queue.FieldHead: sha, queue.FieldBaseBefore: before})
			},
		},
		{name: "no intent", setup: func(*testing.T, *fixture, string, string) {}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			before := f.Run("rev-parse", "main")
			sha := f.submitted(t, "a")
			tc.setup(t, f, sha, before)

			got := f.find(t, doctor.KindLandingInterrupted)

			if !tc.want {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, "a", got[0].Subject)
			assert.Equal(t, "collab land", doctor.Remedy(got[0]))
		})
	}
}

func TestInspectTaskUnreadable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.start(t, "good")
	bad := filepath.Join(f.repo.CommonDir, "collab", "tasks", "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte("{not json"), fileMode))

	got := f.inspect(t)

	require.Equal(t, []string{doctor.KindTaskUnreadable}, kinds(got), "the readable task is still inspected")
	assert.Equal(t, bad, got[0].Subject)
	assert.Contains(t, got[0].Detail, bad)
	assert.Contains(t, got[0].Detail, "corrupt record")
	assert.Equal(t, "repair or remove '"+bad+"'", doctor.Remedy(got[0]))
}

func TestInspectRegistryMissing(t *testing.T) {
	t.Parallel()
	t.Run("agent worktree and branch without any record", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		tk := f.start(t, "a")
		require.NoError(t, os.RemoveAll(filepath.Join(f.repo.CommonDir, "collab")))

		got := f.inspect(t)

		require.Equal(t, []string{doctor.KindRegistryMissing}, kinds(got))
		root := filepath.Join(f.repo.CommonDir, "collab")
		assert.Equal(t, root, got[0].Subject)
		fix := doctor.Remedy(got[0])
		assert.Contains(t, fix, root)
		assert.Contains(t, fix, "git -C <path> status")
		assert.Contains(t, fix, "git log <base>..<branch>")
		assert.NotContains(t, fix, "worktree remove")
		assert.NotContains(t, fix, "branch -d")
		assert.DirExists(t, tk.Worktree)
	})
	t.Run("no agent worktrees or branches", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, newFixture(t).inspect(t))
	})
	t.Run("an unreadable record keeps the orphan findings", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.Run("branch", "agent/ghost")
		require.NoError(t, os.MkdirAll(filepath.Join(f.repo.CommonDir, "collab", "tasks"), dirMode))
		require.NoError(t, os.WriteFile(filepath.Join(f.repo.CommonDir, "collab", "tasks", "bad.json"), []byte("{"), fileMode))

		assert.Equal(t, []string{doctor.KindTaskUnreadable, doctor.KindOrphanBranch}, kinds(f.inspect(t)))
	})
}

type oldGit struct{ gitx.Runner }

func (o oldGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if len(args) == 1 && args[0] == "version" {
		return "git version 2.39.5", nil
	}
	return o.Runner.Run(ctx, dir, args...)
}

func TestInspectGitVersion(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	got, err := doctor.Inspect(context.Background(), oldGit{f.Git}, f.reg, f.repo)

	require.NoError(t, err)
	require.Equal(t, []string{doctor.KindGitVersion}, kinds(got))
	assert.Contains(t, got[0].Detail, "2.39")
	assert.Contains(t, got[0].Detail, gitx.MinVersion().String())
	assert.Contains(t, doctor.Remedy(got[0]), gitx.MinVersion().String())
	assert.Empty(t, f.inspect(t), "the installed git is supported")
}

func TestInspectHookInactive(t *testing.T) {
	t.Parallel()
	tests := []struct {
		setup  func(t *testing.T, f *fixture)
		name   string
		detail string
		want   bool
	}{
		{name: "active hook", setup: func(*testing.T, *fixture) {}},
		{
			name:   "file missing",
			setup:  func(t *testing.T, f *fixture) { require.NoError(t, os.Remove(f.hookFile())) },
			detail: "does not exist", want: true,
		},
		{
			name:   "not executable",
			setup:  func(t *testing.T, f *fixture) { f.writeHook(t, hookScript, fileMode) },
			detail: "not executable", want: true,
		},
		{
			name:   "no collab call",
			setup:  func(t *testing.T, f *fixture) { f.writeHook(t, "#!/bin/sh\nexit 0\n", execMode) },
			detail: "does not contain `collab check-commit`", want: true,
		},
		{
			name: "core.hooksPath points elsewhere",
			setup: func(t *testing.T, f *fixture) {
				dir := filepath.Join(f.Dir, ".githooks")
				require.NoError(t, os.MkdirAll(dir, dirMode))
				f.Run("config", "core.hooksPath", ".githooks")
			},
			detail: ".githooks", want: true,
		},
		{
			name: "absolute core.hooksPath outside the repository without a collab call",
			setup: func(t *testing.T, f *fixture) {
				dir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(dir, "pre-commit"), []byte("#!/bin/sh\nexit 0\n"), fileMode))
				require.NoError(t, os.Chmod(filepath.Join(dir, "pre-commit"), execMode)) // #nosec G302 -- the hook must be executable
				f.Run("config", "core.hooksPath", dir)
			},
			detail: "does not contain `collab check-commit`", want: true,
		},
		{
			name: "core.hooksPath holds an active hook",
			setup: func(t *testing.T, f *fixture) {
				dir := filepath.Join(f.Dir, ".githooks")
				require.NoError(t, os.MkdirAll(dir, dirMode))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "pre-commit"), []byte(hookScript), fileMode))
				require.NoError(t, os.Chmod(filepath.Join(dir, "pre-commit"), execMode)) // #nosec G302 -- the hook must be executable
				f.Run("config", "core.hooksPath", ".githooks")
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tc.setup(t, f)

			got := f.find(t, doctor.KindHookInactive, doctor.WithBase("main"))

			if !tc.want {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Contains(t, got[0].Detail+got[0].Subject, strings.TrimPrefix(tc.detail, "."))
			assert.Contains(t, doctor.Remedy(got[0]), "docs/hooks.md")
		})
	}
}

func TestInspectHookIgnoredWhenNotOptedIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.Run("rm", "-q", ".collab.yaml")
	f.Run("commit", "-q", "-m", "drop collab")
	require.NoError(t, os.Remove(f.hookFile()))

	assert.Empty(t, f.find(t, doctor.KindHookInactive, doctor.WithBase("main")))
	assert.False(t, doctor.OptedIn(context.Background(), f.Git, f.repo.CommonDir, "main"))
	assert.False(t, doctor.OptedIn(context.Background(), f.Git, f.repo.CommonDir, ""))
}

func TestInspectConfigWarning(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		config  string
		details []string
	}{
		{name: "good config has no warning", config: "base: main\nstrict: false\n"},
		{
			name: "bad unknown top-level key", config: "base: main\ngatez:\n  - make\n",
			details: []string{"unknown key \"gatez\""},
		},
		{
			name: "bad unknown key inside an intake rule", config: "base: main\nintake:\n  - pattern: a/*\n    scope: [x]\n    maxx: 2\n",
			details: []string{"intake[0].maxx"},
		},
		{name: "bad unreadable config", config: "base: [\n", details: []string{"invalid config on main"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.Write(".collab.yaml", tc.config)
			f.Commit("config", ".collab.yaml")

			got := f.find(t, doctor.KindConfigWarning, doctor.WithBase("main"))

			require.Len(t, got, len(tc.details))
			for i, d := range tc.details {
				assert.Equal(t, ".collab.yaml", got[i].Subject)
				assert.Contains(t, got[i].Detail, d)
				assert.Contains(t, doctor.Remedy(got[i]), ".collab.yaml")
			}
		})
	}
}
