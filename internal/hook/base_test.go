package hook_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const wideCfg = "base: agent/b\nshared:\n  - other\n"

// recorder remembers the git subcommands it ran.
type recorder struct {
	inner gitx.Runner
	calls []string
	mu    sync.Mutex
}

func (r *recorder) Run(ctx context.Context, dir string, args ...string) (string, error) {
	r.mu.Lock()
	r.calls = append(r.calls, args[0])
	r.mu.Unlock()
	return r.inner.Run(ctx, dir, args...)
}

func TestHooksIgnoreEditedConfigInTaskWorktree(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wt := e.task(t, "a", registry.StateActive, "pkg/a")
	e.Write(".worktrees/a/.collab.yaml", wideCfg)
	ctx := context.Background()

	d, err := hook.CheckWrite(ctx, e.Git, open, filepath.Join(wt, "other", "y.go"))
	require.NoError(t, err)
	assert.False(t, d.Allow, "the edited shared list does not widen the scope")

	d, err = hook.CheckWrite(ctx, e.Git, open, filepath.Join(wt, "pkg", "a", "x.go"))
	require.NoError(t, err)
	assert.True(t, d.Allow)

	e.stage(t, wt, "other/y.go")
	d, err = hook.CheckCommit(ctx, e.Git, open, wt)
	require.NoError(t, err)
	assert.False(t, d.Allow)
}

func TestHooksWithoutLiveTaskLoadTheRefOncePerCall(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := &recorder{inner: e.Git}
	ctx := context.Background()

	d, err := hook.CheckWrite(ctx, rec, open, filepath.Join(e.Dir, "pkg", "x.go"))
	require.NoError(t, err)
	assert.True(t, d.Allow)
	e.stage(t, e.Dir, "pkg/x.go")
	d, err = hook.CheckCommit(ctx, rec, open, e.Dir)
	require.NoError(t, err)
	assert.True(t, d.Allow)
	shows := 0
	for _, c := range rec.calls {
		if c == "show" {
			shows++
		}
	}
	assert.Equal(t, 2, shows, "one config read per call, from the checked-out branch")
}

func TestCheckCommitNeverOptedInStartsNoGit(t *testing.T) {
	t.Parallel()
	e := newPlain(t)
	ctx := context.Background()

	d, err := hook.CheckCommit(ctx, noGit{t}, open, e.Dir)
	require.NoError(t, err)
	assert.True(t, d.Allow)

	wt := e.worktree(t, "w", "feature")
	d, err = hook.CheckCommit(ctx, noGit{t}, open, wt)
	require.NoError(t, err)
	assert.True(t, d.Allow)

	d, err = hook.CheckCommit(ctx, noGit{t}, open, t.TempDir())
	require.NoError(t, err)
	assert.True(t, d.Allow)
}

// startRebaseConflict leaves task a in a conflicted rebase and returns its worktree.
func startRebaseConflict(t *testing.T, e *env) string {
	t.Helper()
	e.Write("pkg/a/x.go", "base\n")
	e.Commit("seed", "pkg/a/x.go")
	wt := e.task(t, "a", registry.StateActive, "pkg/a")
	e.Write(".worktrees/a/pkg/a/x.go", "task\n")
	e.RunIn(wt, "commit", "-am", "task edit")
	e.Write("pkg/a/x.go", "main\n")
	e.Commit("main edit", "pkg/a/x.go")
	_, err := e.Git.Run(context.Background(), wt, "rebase", "main")
	require.Error(t, err, "the rebase must stop on a conflict")
	return wt
}

func TestHooksDuringOwnRebase(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.Write("go.mod", "module x\n")
	e.Commit("mod", "go.mod")
	wt := startRebaseConflict(t, e)
	ctx := context.Background()

	for _, tc := range []struct {
		rel   string
		allow bool
	}{
		{"pkg/a/x.go", true},
		{"go.mod", true},
		{"gen/out.txt", true},
		{"other/z.go", false},
	} {
		d, err := hook.CheckWrite(ctx, e.Git, open, filepath.Join(wt, tc.rel))
		require.NoError(t, err)
		assert.Equal(t, tc.allow, d.Allow, "write %s: %s", tc.rel, d.Reason)
	}

	e.stage(t, wt, "pkg/a/x.go")
	d, err := hook.CheckCommit(ctx, e.Git, open, wt)
	require.NoError(t, err)
	assert.True(t, d.Allow, d.Reason)

	e.stage(t, wt, "other/z.go")
	d, err = hook.CheckCommit(ctx, e.Git, open, wt)
	require.NoError(t, err)
	assert.False(t, d.Allow)
}
