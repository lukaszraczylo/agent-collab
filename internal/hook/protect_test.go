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

const protectYAML = cfgYAML + "protect:\n  - ci\n"

func protectedEnv(t *testing.T, allow bool) (*env, string) {
	t.Helper()
	e := newEnv(t)
	e.Write(".collab.yaml", protectYAML)
	e.Commit("protect ci", ".collab.yaml")
	wt := filepath.Join(e.Dir, ".worktrees", "a")
	e.Run("worktree", "add", "-b", "agent/a", wt)
	require.NoError(t, e.reg.Put(registry.Task{
		ID: "a", Branch: "agent/a", State: registry.StateActive, Scope: []string{"pkg/a", "ci", ".collab.yaml"},
		Worktree: wt, Base: "main", AllowProtected: allow,
	}))
	return e, wt
}

func TestProtectedPaths(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		rel   string
		allow bool
		want  bool
	}{
		{name: "bad protect entry", rel: "ci/build.yml"},
		{name: "bad config file", rel: ".collab.yaml"},
		{name: "good unprotected path", rel: "pkg/a/x.go", want: true},
		{name: "good allowed protect entry", rel: "ci/build.yml", allow: true, want: true},
		{name: "good allowed config file", rel: ".collab.yaml", allow: true, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, wt := protectedEnv(t, tc.allow)
			d := checkWrite(t, e, filepath.Join(wt, tc.rel))
			assert.Equal(t, tc.want, d.Allow, d.Reason)
			e.stage(t, wt, tc.rel)
			c, err := hook.CheckCommit(context.Background(), e.Git, open, wt)
			require.NoError(t, err)
			assert.Equal(t, tc.want, c.Allow, c.Reason)
			if !tc.want {
				want := "protected path " + tc.rel + ": needs coordinator approval: collab scope add a --allow-protected"
				assert.Contains(t, d.Reason, want)
				assert.Contains(t, c.Reason, want)
			}
		})
	}
}

func TestProtectedPathsBaseCheckoutUnchanged(t *testing.T) {
	t.Parallel()
	e, _ := protectedEnv(t, false)
	e.reg = registry.NewFS(filepath.Join(e.Dir, ".git"))
	require.NoError(t, e.reg.Put(registry.Task{ID: "a", Branch: "agent/a", State: registry.StateLanded, Base: "main"}))
	d := checkWrite(t, e, filepath.Join(e.Dir, "ci/build.yml"))
	assert.True(t, d.Allow, d.Reason)
}
