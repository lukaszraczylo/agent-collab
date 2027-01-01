package doctor_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/doctor"
	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
	"github.com/lukaszraczylo/agent-collab/internal/treelock"
)

const (
	dirMode  = 0o750
	fileMode = 0o600
)

type fixture struct {
	*testrepo.Repo
	reg  *registry.FS
	repo gitx.Repo
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	r := testrepo.New(t)
	r.Write(".collab.yaml", "base: main\n")
	r.Commit("enable collab", ".collab.yaml")
	repo, err := gitx.Discover(context.Background(), r.Git, r.Dir)
	require.NoError(t, err)
	f := &fixture{Repo: r, reg: registry.NewFS(repo.CommonDir), repo: repo}
	f.writeHook(t, hookScript, execMode)
	return f
}

const (
	hookScript = "#!/bin/sh\n# collab check-commit\n"
	execMode   = 0o700
)

func (f *fixture) hookFile() string { return filepath.Join(f.repo.CommonDir, "hooks", "pre-commit") }

func (f *fixture) writeHook(t *testing.T, content string, mode os.FileMode) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(f.hookFile()), dirMode))
	require.NoError(t, os.WriteFile(f.hookFile(), []byte(content), fileMode))
	require.NoError(t, os.Chmod(f.hookFile(), mode)) // #nosec G302 -- the hook must be executable
}

// record stores a finished task, so the registry is not empty.
func (f *fixture) record(t *testing.T, id string) {
	t.Helper()
	require.NoError(t, f.reg.Put(registry.Task{ID: id, State: registry.StateLanded, Base: "main", Branch: registry.BranchFor(id)}))
}

func (f *fixture) start(t *testing.T, id string) registry.Task {
	t.Helper()
	tk, err := task.Start(context.Background(), task.Deps{Git: f.Git, Reg: f.reg}, f.Dir,
		task.StartInput{ID: id, Owner: "tester", Scope: []string{"pkg/" + id}})
	require.NoError(t, err)
	return tk
}

func (f *fixture) commit(t *testing.T, id string) {
	t.Helper()
	f.Write(".worktrees/"+id+"/pkg/"+id+"/x.go", "package x\n")
	wt := filepath.Join(f.Dir, ".worktrees", id)
	f.RunIn(wt, "add", "pkg/"+id+"/x.go")
	f.RunIn(wt, "commit", "-m", "work")
}

func (f *fixture) inspect(t *testing.T, opts ...doctor.Option) []doctor.Finding {
	t.Helper()
	out, err := doctor.Inspect(context.Background(), f.Git, f.reg, f.repo, opts...)
	require.NoError(t, err)
	return out
}

func kinds(fs []doctor.Finding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Kind
	}
	return out
}

func TestInspectCleanRepository(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.start(t, "a")
	f.commit(t, "a")
	assert.Empty(t, f.inspect(t))
}

func TestInspectFindings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		setup func(t *testing.T, f *fixture)
		name  string
		want  []string
	}{
		{
			name: "worktree directory missing",
			setup: func(t *testing.T, f *fixture) {
				tk := f.start(t, "a")
				require.NoError(t, os.RemoveAll(tk.Worktree))
			},
			want: []string{doctor.KindWorktreeMissing},
		},
		{
			name: "branch missing",
			setup: func(t *testing.T, f *fixture) {
				tk := f.start(t, "a")
				f.Run("worktree", "remove", "--force", tk.Worktree)
				f.Run("branch", "-D", tk.Branch)
			},
			want: []string{doctor.KindWorktreeMissing, doctor.KindBranchMissing},
		},
		{
			name: "agent branch without task",
			setup: func(t *testing.T, f *fixture) {
				f.record(t, "old")
				f.Run("branch", "agent/ghost")
			},
			want: []string{doctor.KindOrphanBranch},
		},
		{
			name: "abandoned task keeps worktree and branch",
			setup: func(t *testing.T, f *fixture) {
				f.start(t, "a")
				_, err := task.Abandon(context.Background(), task.Deps{Git: f.Git, Reg: testrepo.Patient{FS: f.reg}}, f.Dir, "a")
				require.NoError(t, err)
			},
			want: []string{doctor.KindOrphanBranch, doctor.KindOrphanWorktree},
		},
		{
			name: "land and ratchet leftovers",
			setup: func(t *testing.T, f *fixture) {
				for _, rel := range []string{"land/x", "ratchet/wt-1", "ratchet/cache"} {
					require.NoError(t, os.MkdirAll(filepath.Join(f.repo.CommonDir, "collab", rel), dirMode))
				}
			},
			want: []string{doctor.KindLandLeftover, doctor.KindRatchetLeftover},
		},
		{
			name: "land and ratchet leftovers under the land root",
			setup: func(t *testing.T, f *fixture) {
				root := queue.LandRoot(f.repo.CommonDir)
				for _, rel := range []string{"x", "_ratchet-0123456789ab-1"} {
					require.NoError(t, os.MkdirAll(filepath.Join(root, rel), dirMode))
				}
			},
			want: []string{doctor.KindLandLeftover, doctor.KindRatchetLeftover},
		},
		{
			name: "trees held by a live collab run are not leftovers",
			setup: func(t *testing.T, f *fixture) {
				root := queue.LandRoot(f.repo.CommonDir)
				for _, rel := range []string{"x", "_verify-y", "_ratchet-0123456789ab-1"} {
					tree := filepath.Join(root, rel)
					require.NoError(t, os.MkdirAll(tree, dirMode))
					release, err := treelock.Hold(tree)
					require.NoError(t, err)
					t.Cleanup(func() { _ = release() })
				}
			},
			want: []string{},
		},
		{
			name: "landing tree of a task named ratchet-x is a land leftover",
			setup: func(t *testing.T, f *fixture) {
				require.NoError(t, os.MkdirAll(filepath.Join(queue.LandRoot(f.repo.CommonDir), "ratchet-x"), dirMode))
			},
			want: []string{doctor.KindLandLeftover},
		},
		{
			name: "empty land root is not a finding",
			setup: func(t *testing.T, f *fixture) {
				require.NoError(t, os.MkdirAll(queue.LandRoot(f.repo.CommonDir), dirMode))
			},
			want: []string{},
		},
		{
			name: "land root beside a live task is not a finding",
			setup: func(t *testing.T, f *fixture) {
				f.start(t, "a")
				require.NoError(t, os.MkdirAll(queue.LandRoot(f.repo.CommonDir), dirMode))
			},
			want: []string{},
		},
		{
			name:  "non-agent branch is ignored",
			setup: func(t *testing.T, f *fixture) { f.Run("branch", "feature/x") },
			want:  []string{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tc.setup(t, f)
			assert.Equal(t, tc.want, kinds(f.inspect(t)))
		})
	}
}

func TestInspectRatchetCacheThreshold(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		files int
		want  int
	}{
		{name: "at the limit", files: doctor.MaxCacheFiles, want: 0},
		{name: "over the limit", files: doctor.MaxCacheFiles + 1, want: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			cache := filepath.Join(f.repo.CommonDir, "collab", "ratchet", "cache")
			require.NoError(t, os.MkdirAll(cache, dirMode))
			for i := range tc.files {
				require.NoError(t, os.WriteFile(filepath.Join(cache, fmt.Sprintf("k%03d", i)), []byte("12345"), fileMode))
			}
			got := f.inspect(t)
			require.Len(t, got, tc.want)
			if tc.want == 1 {
				assert.Equal(t, doctor.KindRatchetCache, got[0].Kind)
				assert.Contains(t, got[0].Detail, fmt.Sprintf("%d files", tc.files))
				assert.Contains(t, got[0].Detail, fmt.Sprintf("%d bytes", tc.files*5))
			}
		})
	}
}

func TestInspectIdleTask(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		elapsed time.Duration
		commit  bool
		want    bool
	}{
		{name: "no commits after 25h", elapsed: 25 * time.Hour, want: true},
		{name: "no commits after 23h", elapsed: 23 * time.Hour, want: false},
		{name: "commits after 25h", commit: true, elapsed: 25 * time.Hour, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tk := f.start(t, "a")
			if tc.commit {
				f.commit(t, "a")
			}
			got := f.inspect(t, doctor.WithClock(func() time.Time { return tk.CreatedAt.Add(tc.elapsed) }))
			if tc.want {
				require.Equal(t, []string{doctor.KindIdleTask}, kinds(got))
				assert.Equal(t, "a", got[0].Subject)
				return
			}
			assert.Empty(t, got)
		})
	}
}

func TestInspectOrderIsDeterministic(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.record(t, "old")
	f.Run("branch", "agent/zz")
	f.Run("branch", "agent/aa")
	require.NoError(t, os.MkdirAll(filepath.Join(f.repo.CommonDir, "collab", "land", "t"), dirMode))
	first := f.inspect(t)
	second := f.inspect(t)
	assert.Equal(t, first, second)
	require.Len(t, first, 3)
	assert.Equal(t, "agent/aa", first[0].Subject)
	assert.Equal(t, "agent/zz", first[1].Subject)
	assert.Equal(t, doctor.KindLandLeftover, first[2].Kind)
}

func TestRemedy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		f    doctor.Finding
		want string
	}{
		{"worktree missing", doctor.Finding{Kind: doctor.KindWorktreeMissing, Subject: "a"}, "collab abandon a"},
		{"branch missing", doctor.Finding{Kind: doctor.KindBranchMissing, Subject: "a"}, "collab abandon a"},
		{"idle", doctor.Finding{Kind: doctor.KindIdleTask, Subject: "a"}, "collab abandon a"},
		{"orphan branch", doctor.Finding{Kind: doctor.KindOrphanBranch, Subject: "agent/a"}, "git branch -d 'agent/a'"},
		{"orphan worktree", doctor.Finding{Kind: doctor.KindOrphanWorktree, Subject: "/r/.worktrees/a"}, "git worktree remove '/r/.worktrees/a'"},
		{"land leftover", doctor.Finding{Kind: doctor.KindLandLeftover, Subject: "/g/collab/land/a"}, "rm -rf '/g/collab/land/a' '/g/collab/land/a.lock' && git worktree prune"},
		{"quote in path", doctor.Finding{Kind: doctor.KindRatchetCache, Subject: "/g/it's"}, `rm -rf '/g/it'\''s'`},
		{"unknown kind", doctor.Finding{Kind: "other", Subject: "x"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, doctor.Remedy(tc.f))
		})
	}
}

func TestInspectIdleTaskAfterSyncOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tk := f.start(t, "a")
	f.Write("other.txt", "o\n")
	f.Commit("base moves on", "other.txt")
	res, err := task.Sync(context.Background(), task.Deps{Git: f.Git, Reg: f.reg}, tk.Worktree, "a")
	require.NoError(t, err)
	require.True(t, res.Rebased)

	got := f.inspect(t, doctor.WithClock(func() time.Time { return tk.CreatedAt.Add(25 * time.Hour) }))

	require.Equal(t, []string{doctor.KindUnjournalled, doctor.KindIdleTask}, kinds(got),
		"a task that only synced has no commits of its own; the direct base commit is reported")
}

func TestInspectBaseMissing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		base       string
		wantDetail string
	}{
		{name: "base branch deleted", base: "gone", wantDetail: "gone"},
		{name: "base empty", base: "", wantDetail: "no base"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tk := f.start(t, "a")
			tk.Base = tc.base
			require.NoError(t, f.reg.Put(tk))
			f.Run("branch", "agent/ghost")

			got := f.inspect(t, doctor.WithClock(func() time.Time { return tk.CreatedAt.Add(25 * time.Hour) }))

			require.Equal(t, []string{doctor.KindBaseMissing, doctor.KindOrphanBranch}, kinds(got))
			assert.Equal(t, "a", got[0].Subject)
			assert.Contains(t, got[0].Detail, tc.wantDetail)
			assert.Equal(t, "collab abandon a, or restore the base branch", doctor.Remedy(got[0]))
		})
	}
}
