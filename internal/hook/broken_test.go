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

const brokenYAML = "bogus: [\n"

// breakConfig commits a config that does not parse to the base branch.
func breakConfig(e *env) {
	e.Write(".collab.yaml", brokenYAML)
	e.Commit("break the config", ".collab.yaml")
}

func TestBrokenConfigDeniesWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wt := e.task(t, "a", registry.StateActive, "pkg/a")
	breakConfig(e)
	tests := []struct {
		name  string
		rel   string
		allow bool
	}{
		{name: "bad in-scope write", rel: "pkg/a/x.go"},
		{name: "bad out-of-scope write", rel: "other/x.go"},
		{name: "good config file only", rel: ".collab.yaml", allow: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := checkWrite(t, e, filepath.Join(wt, tc.rel))
			assert.Equal(t, tc.allow, d.Allow, d.Reason)
			if !tc.allow {
				assert.True(t, d.Broken)
				assert.Contains(t, d.Reason, ".collab.yaml")
				assert.Contains(t, d.Reason, "did not find expected")
				assert.Contains(t, d.Reason, hook.EnvFailOpen)
			}
		})
	}
}

func TestBrokenConfigDeniesCommit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		staged []string
		allow  bool
	}{
		{name: "bad source file", staged: []string{"pkg/a/x.go"}},
		{name: "bad config and source", staged: []string{".collab.yaml", "pkg/a/x.go"}},
		{name: "good config only", staged: []string{".collab.yaml"}, allow: true},
		{name: "edge nothing staged", allow: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wt := e.task(t, "a", registry.StateActive, "pkg/a")
			breakConfig(e)
			e.stage(t, wt, tc.staged...)
			d, err := hook.CheckCommit(context.Background(), e.Git, open, wt)
			require.NoError(t, err)
			assert.Equal(t, tc.allow, d.Allow, d.Reason)
			assert.Equal(t, !tc.allow, d.Broken)
		})
	}
}

func TestBrokenConfigDeniesMergeAndWorktree(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	breakConfig(e)
	t.Run("bad merge", func(t *testing.T) {
		t.Parallel()
		d, err := hook.CheckMerge(context.Background(), e.Git, open, e.Dir)
		require.NoError(t, err)
		assert.False(t, d.Allow)
		assert.True(t, d.Broken)
	})
	t.Run("bad worktree", func(t *testing.T) {
		t.Parallel()
		d, err := hook.CheckWorktree(context.Background(), e.Git, open, e.Dir, hook.SourceGit)
		require.NoError(t, err)
		assert.False(t, d.Allow)
		assert.True(t, d.Broken)
	})
}

func TestBrokenConfigAbsentStaysOptIn(t *testing.T) {
	t.Parallel()
	e := newPlain(t)
	d, err := hook.CheckWorktree(context.Background(), e.Git, open, e.Dir, hook.SourceGit)
	require.NoError(t, err)
	assert.True(t, d.Allow)
}

func TestUnknownKeyWarnsAndEnforces(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wt := e.task(t, "a", registry.StateActive, "pkg/a")
	e.Write(".collab.yaml", cfgYAML+"surprise: 1\n")
	e.Commit("add unknown key", ".collab.yaml")
	deny := checkWrite(t, e, filepath.Join(wt, "other/x.go"))
	assert.False(t, deny.Allow)
	assert.NotEmpty(t, deny.Warnings)
	ok := checkWrite(t, e, filepath.Join(wt, "pkg/a/x.go"))
	assert.True(t, ok.Allow, ok.Reason)
	assert.Equal(t, deny.Warnings, ok.Warnings)
}
