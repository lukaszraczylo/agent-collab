package hook_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func checkWrite(t *testing.T, e *env, path string) hook.Decision {
	t.Helper()
	d, err := hook.CheckWrite(context.Background(), e.Git, open, path)
	require.NoError(t, err)
	return d
}

func TestCheckWriteNoOptIn(t *testing.T) {
	t.Parallel()
	t.Run("good no git anywhere, no subprocess", func(t *testing.T) {
		t.Parallel()
		d, err := hook.CheckWrite(context.Background(), noGit{t}, open, filepath.Join(t.TempDir(), "a", "b.go"))
		require.NoError(t, err)
		assert.True(t, d.Allow)
	})
	t.Run("good repo without .collab.yaml, no subprocess", func(t *testing.T) {
		t.Parallel()
		e := newPlain(t)
		for _, rel := range []string{"README.md", "new/dir/file.go"} {
			d, err := hook.CheckWrite(context.Background(), noGit{t}, open, filepath.Join(e.Dir, rel))
			require.NoError(t, err)
			assert.True(t, d.Allow, rel)
		}
	})
	t.Run("bad relative path is an error", func(t *testing.T) {
		t.Parallel()
		_, err := hook.CheckWrite(context.Background(), noGit{t}, open, "pkg/a.go")
		require.Error(t, err)
	})
	t.Run("edge path below a regular file", func(t *testing.T) {
		t.Parallel()
		e := newPlain(t)
		d, err := hook.CheckWrite(context.Background(), noGit{t}, open, filepath.Join(e.Dir, "README.md", "x"))
		require.NoError(t, err)
		assert.True(t, d.Allow)
	})
}

func TestCheckWriteInTaskWorktree(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wt := e.task(t, "a", registry.StateActive, "pkg/a")
	e.task(t, "b", registry.StateQueued, "pkg/b", "docs")
	e.task(t, "old", registry.StateLanded, "legacy")
	e.Write(".worktrees/a/gen/keep", "")
	tests := []struct {
		name      string
		rel       string
		wantIn    []string
		wantAllow bool
	}{
		{name: "good inside scope", rel: "pkg/a/x.go", wantAllow: true},
		{name: "good scope root itself", rel: "pkg/a", wantAllow: true},
		{name: "good new file in a directory that does not exist yet", rel: "pkg/a/new/deep/f.go", wantAllow: true},
		{name: "good shared path", rel: "go.mod", wantAllow: true},
		{name: "good generated path", rel: "gen/out.txt", wantAllow: true},
		{name: "good ignored path outside scope", rel: "build/out.o", wantAllow: true},
		{name: "good path inside the git dir", rel: ".git", wantAllow: true},
		{name: "bad outside every scope", rel: "cmd/main.go", wantIn: []string{"cmd/main.go", "pkg/a", `"a"`}},
		{name: "bad in another task's scope", rel: "pkg/b/y.go", wantIn: []string{"pkg/b/y.go", `"a"`, `"b"`}},
		{name: "bad second scope entry of another task", rel: "docs/readme.md", wantIn: []string{`"b"`}},
		{name: "bad prefix sibling is not covered", rel: "pkg/ab/x.go", wantIn: []string{"pkg/ab/x.go"}},
		{name: "edge landed task holds nothing", rel: "legacy/x.go", wantIn: []string{"legacy/x.go"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := checkWrite(t, e, filepath.Join(wt, tt.rel))
			assert.Equal(t, tt.wantAllow, d.Allow, d.Reason)
			if tt.wantAllow {
				assert.Empty(t, d.Reason)
			}
			for _, s := range tt.wantIn {
				assert.Contains(t, d.Reason, s)
			}
			if !tt.wantAllow && tt.rel == "legacy/x.go" {
				assert.NotContains(t, d.Reason, `"old"`)
			}
		})
	}
	t.Run("good path inside the common git dir", func(t *testing.T) {
		t.Parallel()
		d := checkWrite(t, e, filepath.Join(e.Dir, ".git", "hooks", "pre-commit"))
		assert.True(t, d.Allow)
		d = checkWrite(t, e, filepath.Join(e.Dir, ".git", "worktrees", "a", "HEAD"))
		assert.True(t, d.Allow)
	})
	t.Run("good path through a symlinked directory", func(t *testing.T) {
		t.Parallel()
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink(e.Dir, link))
		inScope := checkWrite(t, e, filepath.Join(link, ".worktrees", "a", "pkg", "a", "x.go"))
		assert.True(t, inScope.Allow, inScope.Reason)
		outScope := checkWrite(t, e, filepath.Join(link, ".worktrees", "a", "cmd", "x.go"))
		assert.False(t, outScope.Allow)
		assert.Contains(t, outScope.Reason, "cmd/x.go")
	})
}

func TestCheckWriteBaseCheckout(t *testing.T) {
	t.Parallel()
	t.Run("bad live tasks block the base checkout", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		e.task(t, "b", registry.StateRejected, "pkg/b")
		for _, rel := range []string{"pkg/a/x.go", "unrelated.go", "go.mod"} {
			d := checkWrite(t, e, filepath.Join(e.Dir, rel))
			assert.False(t, d.Allow, rel)
			assert.Contains(t, d.Reason, "a, b")
			assert.Contains(t, d.Reason, "collab start")
			assert.Contains(t, d.Reason, rel)
		}
	})
	t.Run("good no live task", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "gone", registry.StateAbandoned, "pkg/a")
		e.task(t, "done", registry.StateLanded, "pkg/b")
		assert.True(t, checkWrite(t, e, filepath.Join(e.Dir, "pkg/a/x.go")).Allow)
	})
	t.Run("good empty registry", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		assert.True(t, checkWrite(t, e, filepath.Join(e.Dir, "main.go")).Allow)
	})
	t.Run("good ignored path on the base checkout with live tasks", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		assert.True(t, checkWrite(t, e, filepath.Join(e.Dir, "build", "out.o")).Allow)
	})
	t.Run("edge base checkout through a symlinked directory", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink(e.Dir, link))
		assert.False(t, checkWrite(t, e, filepath.Join(link, "x.go")).Allow)
	})
}

func TestCheckWriteOtherBranches(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.task(t, "a", registry.StateActive, "pkg/a")
	e.task(t, "q", registry.StateQueued, "pkg/q")
	branches := map[string]string{
		"feature":     e.worktree(t, "feature", "feature/z"),
		"detached":    e.worktree(t, "detached", ""),
		"ghost":       e.worktree(t, "ghost", "agent/ghost"),
		"landedtask":  e.worktree(t, "landedtask", "agent/old"),
		"queuedowner": filepath.Join(e.Dir, ".worktrees", "q"),
	}
	require.NoError(t, e.reg.Put(registry.Task{ID: "old", Branch: "agent/old", State: registry.StateLanded, Scope: []string{"pkg/old"}}))
	tests := []struct {
		name      string
		branch    string
		rel       string
		wantIn    string
		wantAllow bool
	}{
		{name: "bad feature branch in a task scope", branch: "feature", rel: "pkg/a/x.go", wantIn: `"a"`},
		{name: "good feature branch outside scopes", branch: "feature", rel: "cmd/x.go", wantAllow: true},
		{name: "good feature branch shared path", branch: "feature", rel: "go.mod", wantAllow: true},
		{name: "bad detached head in a task scope", branch: "detached", rel: "pkg/a/x.go", wantIn: `"a"`},
		{name: "good detached head outside scopes", branch: "detached", rel: "cmd/x.go", wantAllow: true},
		{name: "good detached head generated path", branch: "detached", rel: "gen/out.txt", wantAllow: true},
		{name: "bad agent branch without a record in a task scope", branch: "ghost", rel: "pkg/a/x.go", wantIn: `"a"`},
		{name: "good agent branch without a record elsewhere", branch: "ghost", rel: "cmd/x.go", wantAllow: true},
		{name: "good agent branch whose task landed", branch: "landedtask", rel: "pkg/old/x.go", wantAllow: true},
		{name: "good queued task keeps writing in its own scope", branch: "queuedowner", rel: "pkg/q/x.go", wantAllow: true},
		{name: "bad queued task outside its scope", branch: "queuedowner", rel: "pkg/a/x.go", wantIn: `"q"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := checkWrite(t, e, filepath.Join(branches[tt.branch], tt.rel))
			assert.Equal(t, tt.wantAllow, d.Allow, d.Reason)
			if !tt.wantAllow {
				assert.Contains(t, d.Reason, tt.wantIn)
				assert.Contains(t, d.Reason, tt.rel)
			}
		})
	}
}

func TestCheckWriteErrors(t *testing.T) {
	t.Parallel()
	t.Run("bad broken config file", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		e.Write(".collab.yaml", "bogus: [\n")
		e.Commit("break the config", ".collab.yaml")
		_, err := hook.CheckWrite(context.Background(), e.Git, open, filepath.Join(wt, "x.go"))
		require.Error(t, err)
	})
}

// TestCheckWriteDriftedClaims covers two live claims that overlap because the shared list changed
// after both tasks started. Lean: Collab.Policy.exclusive.
func TestCheckWriteDriftedClaims(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wtA := e.task(t, "a", registry.StateActive, "docs", "go.mod")
	wtB := e.task(t, "b", registry.StateActive, "docs/a.md")
	tests := []struct {
		name      string
		path      string
		wantIn    string
		wantAllow bool
	}{
		{name: "bad own prefix that another task also holds", path: filepath.Join(wtA, "docs", "a.md"), wantIn: `"b"`},
		{name: "bad own path under another task's prefix", path: filepath.Join(wtB, "docs", "a.md"), wantIn: `"a"`},
		{name: "good own path that no other task holds", path: filepath.Join(wtA, "docs", "other.md"), wantAllow: true},
		{name: "good shared path in both claims", path: filepath.Join(wtA, "go.mod"), wantAllow: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := checkWrite(t, e, tt.path)
			assert.Equal(t, tt.wantAllow, d.Allow, d.Reason)
			if !tt.wantAllow {
				assert.Contains(t, d.Reason, tt.wantIn)
			}
		})
	}
}
