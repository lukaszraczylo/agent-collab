package hook_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

const (
	strictOn   = "strict: true\n"
	strictOff  = "strict: false\n"
	wantStrict = "strict mode"
	wantStart  = "collab start <id> --scope <prefix>"
	wantLand   = "collab land"
)

// newConfigured returns a repository on main whose committed config is cfgYAML plus extra.
func newConfigured(t *testing.T, extra string) *env {
	t.Helper()
	e := newPlain(t)
	e.Write(".collab.yaml", cfgYAML+extra)
	e.Write(".gitignore", "build/\n")
	e.Commit("collab config", ".collab.yaml", ".gitignore")
	return e
}

func checkMerge(t *testing.T, e *env, dir string) hook.Decision {
	t.Helper()
	d, err := hook.CheckMerge(context.Background(), e.Git, open, dir)
	require.NoError(t, err)
	return d
}

func TestStrictCheckWrite(t *testing.T) {
	t.Parallel()
	t.Run("bad base checkout without a live task", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		e.task(t, "gone", registry.StateAbandoned, "pkg/a")
		for _, rel := range []string{"pkg/a/x.go", "unrelated.go", "go.mod"} {
			d := checkWrite(t, e, filepath.Join(e.Dir, rel))
			assert.False(t, d.Allow, rel)
			assert.Contains(t, d.Reason, wantStrict)
			assert.Contains(t, d.Reason, wantStart)
			assert.Contains(t, d.Reason, rel)
		}
	})
	t.Run("bad empty registry", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		assert.False(t, checkWrite(t, e, filepath.Join(e.Dir, "main.go")).Allow)
	})
	t.Run("bad live task names the task and the mode", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		e.task(t, "a", registry.StateActive, "pkg/a")
		d := checkWrite(t, e, filepath.Join(e.Dir, "main.go"))
		assert.False(t, d.Allow)
		assert.Contains(t, d.Reason, wantStrict)
		assert.Contains(t, d.Reason, "a")
	})
	t.Run("bad editing the base working-tree config does not switch it off", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		e.Write(".collab.yaml", cfgYAML+strictOff)
		assert.False(t, checkWrite(t, e, filepath.Join(e.Dir, "main.go")).Allow)
	})
	t.Run("good default and explicit false keep the old behaviour", func(t *testing.T) {
		t.Parallel()
		for _, extra := range []string{"", strictOff} {
			e := newConfigured(t, extra)
			assert.True(t, checkWrite(t, e, filepath.Join(e.Dir, "main.go")).Allow, extra)
		}
	})
	t.Run("good task worktree and feature branch", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		assert.True(t, checkWrite(t, e, filepath.Join(wt, "pkg/a/x.go")).Allow)
		assert.False(t, checkWrite(t, e, filepath.Join(wt, "cmd/x.go")).Allow)
		feat := e.worktree(t, "feat", "feature/x")
		assert.True(t, checkWrite(t, e, filepath.Join(feat, "cmd/x.go")).Allow)
	})
	t.Run("good ignored path and detached head", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		assert.True(t, checkWrite(t, e, filepath.Join(e.Dir, "build", "out.o")).Allow)
		det := e.worktree(t, "queue", "")
		assert.True(t, checkWrite(t, e, filepath.Join(det, "cmd/x.go")).Allow)
	})
	t.Run("good not opted in starts no git", func(t *testing.T) {
		t.Parallel()
		e := newPlain(t)
		d, err := hook.CheckWrite(context.Background(), noGit{t}, open, filepath.Join(e.Dir, "x.go"))
		require.NoError(t, err)
		assert.True(t, d.Allow)
	})
}

func TestStrictCheckCommit(t *testing.T) {
	t.Parallel()
	t.Run("bad base commit without a live task", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		e.stage(t, e.Dir, "pkg/a/x.go")
		d := checkCommit(t, e, e.Dir)
		assert.False(t, d.Allow)
		assert.Contains(t, d.Reason, wantStrict)
		assert.Contains(t, d.Reason, wantStart)
		assert.Contains(t, d.Reason, "pkg/a/x.go")
	})
	t.Run("good default keeps committing on the base without tasks", func(t *testing.T) {
		t.Parallel()
		for _, extra := range []string{"", strictOff} {
			e := newConfigured(t, extra)
			e.stage(t, e.Dir, "pkg/a/x.go")
			assert.True(t, checkCommit(t, e, e.Dir).Allow, extra)
		}
	})
	t.Run("good task worktree commit in scope", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		e.stage(t, wt, "pkg/a/x.go")
		assert.True(t, checkCommit(t, e, wt).Allow)
	})
	t.Run("edge conflicted merge on the base is not blocked", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		e.Run("branch", "side")
		e.Write("main-only.txt", "m\n")
		e.Commit("main moves", "main-only.txt")
		e.Run("checkout", "-q", "side")
		e.Write("side.txt", "s\n")
		e.Commit("side moves", "side.txt")
		e.Run("checkout", "-q", "main")
		e.Run("merge", "--no-commit", "--no-ff", "side")
		assert.True(t, checkCommit(t, e, e.Dir).Allow)
	})
}

func TestCheckMerge(t *testing.T) {
	t.Parallel()
	t.Run("bad base checkout with a live task", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, "")
		e.task(t, "a", registry.StateActive, "pkg/a")
		d := checkMerge(t, e, e.Dir)
		assert.False(t, d.Allow)
		assert.Contains(t, d.Reason, wantLand)
	})
	t.Run("bad strict base checkout without a task", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		d := checkMerge(t, e, e.Dir)
		assert.False(t, d.Allow)
		assert.Contains(t, d.Reason, wantLand)
		assert.Contains(t, d.Reason, wantStrict)
	})
	t.Run("good default base checkout without a live task", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, "")
		e.task(t, "gone", registry.StateAbandoned, "pkg/a")
		assert.True(t, checkMerge(t, e, e.Dir).Allow)
	})
	t.Run("good task worktree, feature branch and detached head", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		assert.True(t, checkMerge(t, e, wt).Allow)
		assert.True(t, checkMerge(t, e, e.worktree(t, "feat", "feature/x")).Allow)
		assert.True(t, checkMerge(t, e, e.worktree(t, "queue", "")).Allow)
	})
	t.Run("good not opted in starts no git", func(t *testing.T) {
		t.Parallel()
		e := newPlain(t)
		for _, dir := range []string{e.Dir, e.worktree(t, "w", "feature"), t.TempDir()} {
			d, err := hook.CheckMerge(context.Background(), noGit{t}, open, dir)
			require.NoError(t, err)
			assert.True(t, d.Allow, dir)
		}
	})
	t.Run("edge a task cannot switch strict off for the base", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, strictOn)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		e.Write(".worktrees/a/.collab.yaml", cfgYAML+strictOff)
		assert.False(t, checkMerge(t, e, e.Dir).Allow)
		assert.True(t, checkMerge(t, e, wt).Allow)
	})
}

func TestCheckCommitIntegrationAllowance(t *testing.T) {
	t.Parallel()
	t.Run("bad plain commit on the base while a task is live", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, "")
		e.task(t, "a", registry.StateActive, "pkg/a")
		e.stage(t, e.Dir, "pkg/a/x.go")
		assert.False(t, checkCommit(t, e, e.Dir).Allow)
	})
	t.Run("bad task rebase in progress does not open the base checkout", func(t *testing.T) {
		t.Parallel()
		e := newConfigured(t, "")
		e.Write("go.mod", "module x\n")
		e.Commit("mod", "go.mod")
		wt := startRebaseConflict(t, e)
		require.DirExists(t, filepath.Join(e.Dir, ".git", "worktrees", "a", "rebase-merge"))
		e.stage(t, e.Dir, "other/y.go")
		assert.False(t, checkCommit(t, e, e.Dir).Allow)
		e.stage(t, wt, "pkg/a/x.go")
		assert.True(t, checkCommit(t, e, wt).Allow, "the rebase of the task itself continues")
	})
}
