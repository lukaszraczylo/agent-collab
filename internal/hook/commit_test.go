package hook_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/hook"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
)

func checkCommit(t *testing.T, e *env, dir string) hook.Decision {
	t.Helper()
	d, err := hook.CheckCommit(context.Background(), e.Git, open, dir)
	require.NoError(t, err)
	return d
}

func TestCheckCommitTaskWorktree(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		staged    []string
		wantIn    []string
		wantNot   []string
		wantAllow bool
	}{
		{name: "good inside scope", staged: []string{"pkg/a/x.go", "pkg/a/y/z.go"}, wantAllow: true},
		{name: "good shared and generated", staged: []string{"go.mod", "gen/out.txt", "pkg/a/x.go"}, wantAllow: true},
		{name: "bad outside scope", staged: []string{"cmd/main.go"}, wantIn: []string{"cmd/main.go", "pkg/a"}},
		{
			name: "bad mixed lists only the offenders", staged: []string{"pkg/a/x.go", "cmd/main.go", "pkg/b/y.go"},
			wantIn: []string{"cmd/main.go", "pkg/b/y.go", `"b"`}, wantNot: []string{"pkg/a/x.go:"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wt := e.task(t, "a", registry.StateActive, "pkg/a")
			e.task(t, "b", registry.StateActive, "pkg/b")
			e.stage(t, wt, tt.staged...)
			d := checkCommit(t, e, wt)
			assert.Equal(t, tt.wantAllow, d.Allow, d.Reason)
			for _, s := range tt.wantIn {
				assert.Contains(t, d.Reason, s)
			}
			for _, s := range tt.wantNot {
				assert.NotContains(t, d.Reason, s)
			}
		})
	}
	t.Run("edge dir is a subdirectory of the worktree", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		e.stage(t, wt, "cmd/main.go")
		d := checkCommit(t, e, wt+"/cmd")
		assert.False(t, d.Allow)
		assert.Contains(t, d.Reason, "cmd/main.go")
	})
	t.Run("edge nothing staged", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		assert.True(t, checkCommit(t, e, wt).Allow)
	})
	t.Run("edge more than twenty offending paths", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		var files []string
		for i := range 25 {
			files = append(files, fmt.Sprintf("cmd/f%02d.go", i))
		}
		e.stage(t, wt, files...)
		d := checkCommit(t, e, wt)
		assert.False(t, d.Allow)
		assert.Contains(t, d.Reason, "cmd/f19.go")
		assert.NotContains(t, d.Reason, "cmd/f20.go")
		assert.Contains(t, d.Reason, "and 5 more")
	})
	t.Run("edge exactly twenty offending paths are all listed", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		wt := e.task(t, "a", registry.StateActive, "pkg/a")
		var files []string
		for i := range 20 {
			files = append(files, fmt.Sprintf("cmd/f%02d.go", i))
		}
		e.stage(t, wt, files...)
		d := checkCommit(t, e, wt)
		assert.Contains(t, d.Reason, "cmd/f19.go")
		assert.NotContains(t, d.Reason, "more")
	})
}

func TestCheckCommitBaseBranch(t *testing.T) {
	t.Parallel()
	t.Run("bad live tasks block a direct commit", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		e.stage(t, e.Dir, "any/file.go", "go.mod")
		d := checkCommit(t, e, e.Dir)
		assert.False(t, d.Allow)
		assert.Contains(t, d.Reason, `a`)
		assert.Contains(t, d.Reason, "collab start")
		assert.Contains(t, d.Reason, "any/file.go")
		assert.Contains(t, d.Reason, "go.mod")
	})
	t.Run("good no live task", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateAbandoned, "pkg/a")
		e.stage(t, e.Dir, "pkg/a/x.go")
		assert.True(t, checkCommit(t, e, e.Dir).Allow)
	})
	t.Run("edge merge in progress is not blocked", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		e.Run("branch", "side")
		e.Write("main-only.txt", "m\n")
		e.Commit("main moves", "main-only.txt")
		e.Run("checkout", "-q", "side")
		e.Write("side.txt", "s\n")
		e.Commit("side moves", "side.txt")
		e.Run("checkout", "-q", "main")
		e.Run("merge", "--no-commit", "--no-ff", "side")
		require.FileExists(t, e.Dir+"/.git/MERGE_HEAD")
		assert.True(t, checkCommit(t, e, e.Dir).Allow)

		e.Run("merge", "--abort")
		e.Run("checkout", "side", "--", "side.txt")
		assert.False(t, checkCommit(t, e, e.Dir).Allow, "same staged path without a merge is blocked")
	})
}

func TestCheckCommitOtherBranches(t *testing.T) {
	t.Parallel()
	t.Run("bad detached head stages a path in a task scope", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		wt := e.worktree(t, "queue", "")
		e.stage(t, wt, "pkg/a/x.go")
		d := checkCommit(t, e, wt)
		assert.False(t, d.Allow)
		assert.Contains(t, d.Reason, `"a"`)
	})
	t.Run("good detached head regenerates generated paths", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		wt := e.worktree(t, "queue", "")
		e.stage(t, wt, "gen/out.txt", "cmd/other.go")
		assert.True(t, checkCommit(t, e, wt).Allow)
	})
	t.Run("good feature branch outside scopes", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.task(t, "a", registry.StateActive, "pkg/a")
		wt := e.worktree(t, "feat", "feature/x")
		e.stage(t, wt, "cmd/x.go")
		assert.True(t, checkCommit(t, e, wt).Allow)
	})
}

func TestCheckCommitNoOptIn(t *testing.T) {
	t.Parallel()
	t.Run("good repo without .collab.yaml", func(t *testing.T) {
		t.Parallel()
		e := newPlain(t)
		e.stage(t, e.Dir, "x.go")
		assert.True(t, checkCommit(t, e, e.Dir).Allow)
	})
	t.Run("good not a repository", func(t *testing.T) {
		t.Parallel()
		e := newPlain(t)
		assert.True(t, checkCommit(t, e, t.TempDir()).Allow)
	})
}

// A sender continues a released task by committing in its worktree.
func TestCheckCommitReleasedTask(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wt := e.task(t, "a", registry.StateActive, "pkg/a")
	e.task(t, "b", registry.StateActive, "pkg/b")
	tk, err := e.reg.Get("a")
	require.NoError(t, err)
	tk.State, tk.Owner = registry.StateAbandoned, "peer"
	require.NoError(t, e.reg.Put(tk))
	offers := filepath.Join(e.Dir, ".git", "collab", "offers")
	require.NoError(t, os.MkdirAll(offers, dirMode))
	require.NoError(t, os.WriteFile(filepath.Join(offers, "a.json"), []byte(`{"task":"a","from":"s1","from_label":"lead",`+
		`"to":"s2","to_label":"peer","socket":"/tmp/s.sock","to_socket":"/tmp/r.sock","brief":"b","state":"withdrawn"}`), fileMode))

	for _, c := range []struct {
		name, session, socket string
		allow                 bool
	}{
		{"good sender", "s1", "/tmp/s.sock", true},
		{"bad receiver", "s2", "/tmp/r.sock", false},
		{"bad receiver after clear", "s3", "/tmp/r.sock", false},
	} {
		d, err := hook.CheckCommitBy(t.Context(), e.Git, open, wt,
			hook.Caller{Session: func(string) string { return c.session }, Socket: c.socket})
		require.NoError(t, err)
		assert.Equal(t, c.allow, d.Allow, "%s: %s", c.name, d.Reason)
	}
}
