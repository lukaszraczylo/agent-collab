package queue_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/check"
	"github.com/lukaszraczylo/agent-collab/internal/leftover"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/testrepo"
)

// A submodule that .gitmodules hides from git diff still counts as a change of the task.
func TestLandSeesHiddenSubmodule(t *testing.T) {
	t.Parallel()
	bump := func(t *testing.T, cfg string, scope ...string) (*env, []string) {
		t.Helper()
		e := newEnv(t, cfg, nil)
		e.repo.HiddenSubmodule("vendor/lib", testrepo.LinkSHA("1"))
		task := e.addTask("a", map[string]string{"pkg/a.txt": "a\n"})
		e.repo.StageGitlink(task.Worktree, "vendor/lib", testrepo.LinkSHA("2"))
		e.git(task.Worktree, "commit", "-m", "bump")
		e.setTask("a", func(tk *registry.Task) {
			tk.SubmittedSHA = e.git(task.Worktree, "rev-parse", "HEAD")
			tk.Scope = scope
		})
		e.opts.Checks = []check.Check{leftover.Scope(e.repo.Git)}
		var states []string
		for _, o := range e.mustLand() {
			states = append(states, string(o.State)+" "+o.Detail)
		}
		return e, states
	}

	t.Run("out of scope is rejected", func(t *testing.T) {
		t.Parallel()
		_, out := bump(t, plainCfg, "pkg")
		require.Len(t, out, 1)
		assert.Contains(t, out[0], string(registry.StateRejected))
		assert.Contains(t, out[0], "vendor/lib")
	})

	t.Run("protected is held", func(t *testing.T) {
		t.Parallel()
		e, out := bump(t, "base: main\nprotect:\n  - vendor\n", ".")
		require.Len(t, out, 1)
		assert.Contains(t, out[0], "protected paths vendor/lib")
		assert.Len(t, e.events("protected-held"), 1)
	})
}
