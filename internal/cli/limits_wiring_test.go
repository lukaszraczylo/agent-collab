package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/lukaszraczylo/agent-collab/internal/cli"
)

// limit adds a handoff section to the config on the base branch.
func (h *harness) limit(section string) {
	h.t.Helper()
	h.repo.Write(".collab.yaml", configYAML+"handoff: "+section+"\n")
	h.repo.Commit("handoff limits", ".collab.yaml")
}

func TestSpawnCommandHasNoLimitByDefault(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)

	for range 8 {
		h.mustOK(a.run("", "spawn", b.config))
	}

	assert.Len(t, f.launches, 8)
}

func TestSpawnCommandReadsTheLimitFromTheBaseBranchOnly(t *testing.T) {
	t.Parallel()
	h, f, a, b := spawnSetup(t)
	h.limit("{max_spawned: 1}")
	// An uncommitted change cannot lift the limit.
	h.repo.Write(".collab.yaml", configYAML)

	h.mustOK(a.run("", "spawn", b.config))
	r := a.run("", "spawn", b.config)

	assert.Equal(t, cli.ExitError, r.code)
	assert.Contains(t, r.err, "spawn limit reached")
	assert.Len(t, f.launches, 1)
}
